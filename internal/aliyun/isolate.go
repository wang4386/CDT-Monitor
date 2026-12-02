package aliyun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

const (
	isolationSecurityGroupName = "cdt-monitor-net-isolate"
	isolationSecurityGroupDesc = "Auto-managed by CDT-Monitor for over-threshold network isolation"
)

type IsolationState struct {
	InstanceID       string   `json:"instance_id,omitempty"`
	RegionID         string   `json:"region_id,omitempty"`
	IsolationGroupID string   `json:"isolation_group_id"`
	OriginalGroupIDs []string `json:"original_group_ids"`
	Applied          bool     `json:"applied,omitempty"`
	IPv6Protected    bool     `json:"ipv6_protected,omitempty"`
}

// ErrNoValidOriginalGroups indicates every recorded original security group failed to reattach.
var ErrNoValidOriginalGroups = errors.New("cannot restore network: no valid original security group attached")

// ErrIsolationJoinDenied indicates that the first join was rejected without any membership change.
var ErrIsolationJoinDenied = errors.New("首次加入安全组被拒绝")

// NetworkIsolator is an optional Provider extension supporting zero-traffic
// network isolation via security group replacement while keeping EIP attached.
type NetworkIsolator interface {
	IsolateInstanceNetwork(ctx context.Context, account domain.Account, secret string, beforeApply func(IsolationState) error) (IsolationState, error)
	RestoreInstanceNetwork(ctx context.Context, account domain.Account, secret string, state IsolationState) error
	VerifyIsolationPermissions(ctx context.Context, account domain.Account, secret string) error
}

// IsPermissionError reports whether an Aliyun API error is a RAM authorization / permission failure.
func IsPermissionError(err error) bool {
	return err != nil && isPermissionFailure(err.Error())
}

func isPermissionFailure(message string) bool {
	lower := strings.ToLower(message)
	return strings.Contains(lower, "forbidden") ||
		strings.Contains(lower, "nopermission") ||
		strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "accessdenied") ||
		strings.Contains(lower, "not authorized")
}

func wrapPermissionError(action string, err error) error {
	if err == nil {
		return nil
	}
	if IsPermissionError(err) {
		return fmt.Errorf("缺少阿里云权限 %s: %w", action, err)
	}
	return err
}

// VerifyIsolationPermissions checks ECS reads and whether the instance can be
// isolated through its primary network interface.
func (c *Client) VerifyIsolationPermissions(ctx context.Context, account domain.Account, secret string) error {
	if strings.TrimSpace(account.InstanceID) == "" {
		return nil
	}
	vpcID, currentGroups, _, err := c.describeInstanceSecurityGroups(ctx, account, secret)
	if err != nil {
		return err
	}
	if strings.TrimSpace(vpcID) == "" {
		return fmt.Errorf("instance %s has no VPC ID", account.InstanceID)
	}
	_, _, err = c.isolationSecurityGroup(ctx, account, secret, vpcID, currentGroups, false, false)
	return err
}

func (c *Client) IsolateInstanceNetwork(ctx context.Context, account domain.Account, secret string, beforeApply func(IsolationState) error) (IsolationState, error) {
	if strings.TrimSpace(account.InstanceID) == "" {
		return IsolationState{}, errors.New("instance_id is required for network isolation")
	}
	vpcID, currentGroups, describedIPv6, err := c.describeInstanceSecurityGroups(ctx, account, secret)
	if err != nil {
		return IsolationState{}, err
	}
	if strings.TrimSpace(vpcID) == "" {
		return IsolationState{}, fmt.Errorf("instance %s has no VPC ID", account.InstanceID)
	}

	requireIPv6 := strings.TrimSpace(account.PublicIPv6) != "" || describedIPv6
	isoGroupID, ipv6Protected, err := c.ensureIsolationSecurityGroup(ctx, account, secret, vpcID, currentGroups, requireIPv6)
	if err != nil {
		return IsolationState{}, err
	}

	var originalIDs []string
	alreadyJoined := false
	for _, sg := range currentGroups {
		if sg == isoGroupID {
			alreadyJoined = true
			continue
		}
		originalIDs = append(originalIDs, sg)
	}

	state := IsolationState{
		InstanceID:       account.InstanceID,
		RegionID:         account.RegionID,
		IsolationGroupID: isoGroupID,
		OriginalGroupIDs: originalIDs,
		Applied:          false,
		IPv6Protected:    ipv6Protected,
	}
	// Persist the recovery snapshot BEFORE detaching any original security group
	// so partial failures or restarts never lose original group IDs.
	if beforeApply != nil {
		if err := beforeApply(state); err != nil {
			return IsolationState{}, err
		}
	}

	host := "ecs." + account.RegionID + ".aliyuncs.com"
	if !alreadyJoined {
		_, joinErr := c.call(ctx, account.AccessKeyID, secret, account.RegionID, host, "2014-05-26", "JoinSecurityGroup", map[string]string{
			"RegionId":        account.RegionID,
			"InstanceId":      account.InstanceID,
			"SecurityGroupId": isoGroupID,
		})
		// A denied retry cannot rule out success on an earlier attempt.
		if denied, ok := joinErr.(*rpcResponseError); ok && !denied.retried && isPermissionFailure(denied.code) {
			return IsolationState{}, fmt.Errorf("%w: %w", ErrIsolationJoinDenied, wrapPermissionError("ecs:JoinSecurityGroup", joinErr))
		}
		if joinErr != nil && isInstanceSecurityGroupLimitError(joinErr) && len(originalIDs) > 1 {
			// At the ECS security-group quota limit, detach one original group (keeping >=1 attached)
			// after beforeApply saved all original IDs, then retry JoinSecurityGroup.
			victim := originalIDs[len(originalIDs)-1]
			if _, leaveErr := c.call(ctx, account.AccessKeyID, secret, account.RegionID, host, "2014-05-26", "LeaveSecurityGroup", map[string]string{
				"RegionId":        account.RegionID,
				"InstanceId":      account.InstanceID,
				"SecurityGroupId": victim,
			}); leaveErr == nil || IsNotFoundError(leaveErr) {
				_, joinErr = c.call(ctx, account.AccessKeyID, secret, account.RegionID, host, "2014-05-26", "JoinSecurityGroup", map[string]string{
					"RegionId":        account.RegionID,
					"InstanceId":      account.InstanceID,
					"SecurityGroupId": isoGroupID,
				})
			} else if IsPermissionError(leaveErr) {
				return IsolationState{}, wrapPermissionError("ecs:LeaveSecurityGroup", leaveErr)
			}
		}
		if joinErr != nil {
			return IsolationState{}, wrapPermissionError("ecs:JoinSecurityGroup", joinErr)
		}
	}
	for _, origID := range originalIDs {
		if _, err := c.call(ctx, account.AccessKeyID, secret, account.RegionID, host, "2014-05-26", "LeaveSecurityGroup", map[string]string{
			"RegionId":        account.RegionID,
			"InstanceId":      account.InstanceID,
			"SecurityGroupId": origID,
		}); err != nil && !IsNotFoundError(err) {
			return IsolationState{}, wrapPermissionError("ecs:LeaveSecurityGroup", err)
		}
	}

	state.Applied = true
	return state, nil
}

func (c *Client) RestoreInstanceNetwork(ctx context.Context, account domain.Account, secret string, state IsolationState) error {
	if strings.TrimSpace(account.InstanceID) == "" {
		return errors.New("instance_id is required to restore network")
	}
	if len(state.OriginalGroupIDs) == 0 {
		return errors.New("cannot restore network: original security group list is empty")
	}
	host := "ecs." + account.RegionID + ".aliyuncs.com"
	// Always join original security groups before leaving the isolation group
	// because Aliyun ECS requires every instance to belong to at least one group.
	// If one original group was deleted externally, continue reattaching surviving ones.
	joinedAny := 0
	leftIsolation := false
	var lastErr error
	for _, origID := range state.OriginalGroupIDs {
		if strings.TrimSpace(origID) == "" {
			continue
		}
		_, err := c.call(ctx, account.AccessKeyID, secret, account.RegionID, host, "2014-05-26", "JoinSecurityGroup", map[string]string{
			"RegionId":        account.RegionID,
			"InstanceId":      account.InstanceID,
			"SecurityGroupId": origID,
		})
		if err != nil && isInstanceSecurityGroupLimitError(err) && !leftIsolation && joinedAny > 0 && strings.TrimSpace(state.IsolationGroupID) != "" {
			// At the ECS security-group quota limit, detach the isolation group once at least
			// one original group is confirmed attached so the remaining original groups fit.
			if _, leaveErr := c.call(ctx, account.AccessKeyID, secret, account.RegionID, host, "2014-05-26", "LeaveSecurityGroup", map[string]string{
				"RegionId":        account.RegionID,
				"InstanceId":      account.InstanceID,
				"SecurityGroupId": state.IsolationGroupID,
			}); leaveErr == nil || IsNotFoundError(leaveErr) {
				leftIsolation = true
				_, err = c.call(ctx, account.AccessKeyID, secret, account.RegionID, host, "2014-05-26", "JoinSecurityGroup", map[string]string{
					"RegionId":        account.RegionID,
					"InstanceId":      account.InstanceID,
					"SecurityGroupId": origID,
				})
			} else if IsPermissionError(leaveErr) {
				return wrapPermissionError("ecs:LeaveSecurityGroup", leaveErr)
			}
		}
		if err != nil {
			if isDuplicateError(err) {
				joinedAny++
				continue
			}
			if IsPermissionError(err) {
				return wrapPermissionError("ecs:JoinSecurityGroup", err)
			}
			if IsInstanceNotFoundError(err) {
				return err
			}
			lastErr = err
			if IsNotFoundError(err) {
				continue
			}
			return err
		}
		joinedAny++
	}
	if joinedAny == 0 {
		if lastErr != nil {
			return fmt.Errorf("%w: %v", ErrNoValidOriginalGroups, lastErr)
		}
		return ErrNoValidOriginalGroups
	}
	if !leftIsolation && strings.TrimSpace(state.IsolationGroupID) != "" {
		if _, err := c.call(ctx, account.AccessKeyID, secret, account.RegionID, host, "2014-05-26", "LeaveSecurityGroup", map[string]string{
			"RegionId":        account.RegionID,
			"InstanceId":      account.InstanceID,
			"SecurityGroupId": state.IsolationGroupID,
		}); err != nil && !IsNotFoundError(err) {
			return wrapPermissionError("ecs:LeaveSecurityGroup", err)
		}
	}
	return nil
}

func (c *Client) describeInstanceSecurityGroups(ctx context.Context, account domain.Account, secret string) (string, []string, bool, error) {
	idsJSON, err := json.Marshal([]string{account.InstanceID})
	if err != nil {
		return "", nil, false, err
	}
	host := "ecs." + account.RegionID + ".aliyuncs.com"
	result, err := c.call(ctx, account.AccessKeyID, secret, account.RegionID, host, "2014-05-26", "DescribeInstances", map[string]string{
		"RegionId":               account.RegionID,
		"InstanceIds":            string(idsJSON),
		"AdditionalAttributes.1": "NETWORK_PRIMARY_ENI_IP",
	})
	if err != nil {
		return "", nil, false, wrapPermissionError("ecs:DescribeInstances", err)
	}
	instances := nestedSlice(result, "Instances", "Instance")
	if len(instances) == 0 {
		return "", nil, false, fmt.Errorf("instance %q not found", account.InstanceID)
	}
	inst, ok := instances[0].(map[string]any)
	if !ok {
		return "", nil, false, errors.New("invalid DescribeInstances payload")
	}
	vpcID, groups, secondaryENI := inspectInstanceSecurity(inst)
	if secondaryENI != "" {
		return "", nil, false, fmt.Errorf("instance %s has secondary ENI (%s); instance-level security group isolation only covers primary interface", account.InstanceID, secondaryENI)
	}
	hasIPv6 := firstAddress(inst["Ipv6Address"]) != "" || firstAddress(inst["Ipv6Addresses"]) != "" || firstNetworkInterfaceIPv6(inst) != ""
	return vpcID, groups, hasIPv6, nil
}

func inspectInstanceSecurity(inst map[string]any) (vpcID string, groups []string, secondaryENI string) {
	for _, item := range nestedSlice(inst, "NetworkInterfaces", "NetworkInterface") {
		if nic, ok := item.(map[string]any); ok {
			if strings.EqualFold(strings.TrimSpace(stringValue(nic["Type"])), "Secondary") {
				secondaryENI = strings.TrimSpace(stringValue(nic["NetworkInterfaceId"]))
				if secondaryENI == "" {
					secondaryENI = "secondary"
				}
				break
			}
		}
	}
	if vpcAttrs, ok := inst["VpcAttributes"].(map[string]any); ok {
		vpcID = stringValue(vpcAttrs["VpcId"])
	}
	rawGroups := nestedSlice(inst, "SecurityGroupIds", "SecurityGroupId")
	groups = make([]string, 0, len(rawGroups))
	for _, g := range rawGroups {
		if id := strings.TrimSpace(stringValue(g)); id != "" {
			groups = append(groups, id)
		}
	}
	return vpcID, groups, secondaryENI
}

func (c *Client) ensureIsolationSecurityGroup(ctx context.Context, account domain.Account, secret, vpcID string, attachedGroups []string, requireIPv6 bool) (string, bool, error) {
	return c.isolationSecurityGroup(ctx, account, secret, vpcID, attachedGroups, requireIPv6, true)
}

func (c *Client) isolationSecurityGroup(ctx context.Context, account domain.Account, secret, vpcID string, attachedGroups []string, requireIPv6, prepare bool) (string, bool, error) {
	host := "ecs." + account.RegionID + ".aliyuncs.com"
	attachedSet := make(map[string]bool, len(attachedGroups))
	for _, sg := range attachedGroups {
		if id := strings.TrimSpace(sg); id != "" {
			attachedSet[id] = true
		}
	}
	var groupID string
	targetGroupType := "normal"
	// First inspect currently attached security groups directly by ID so pagination
	// in name-based lookups can never overlook an already-attached isolation group,
	// and detect whether the instance uses enterprise (advanced) security groups.
	if len(attachedSet) > 0 {
		if idsJSON, err := json.Marshal(attachedGroups); err == nil {
			resAttached, err := c.call(ctx, account.AccessKeyID, secret, account.RegionID, host, "2014-05-26", "DescribeSecurityGroups", map[string]string{
				"RegionId":         account.RegionID,
				"VpcId":            vpcID,
				"SecurityGroupIds": string(idsJSON),
			})
			if err != nil {
				return "", false, wrapPermissionError("ecs:DescribeSecurityGroups", err)
			}
			for _, item := range nestedSlice(resAttached, "SecurityGroups", "SecurityGroup") {
				obj, ok := item.(map[string]any)
				if !ok {
					continue
				}
				candidate := strings.TrimSpace(stringValue(obj["SecurityGroupId"]))
				sgType := strings.ToLower(strings.TrimSpace(stringValue(obj["SecurityGroupType"])))
				if sgType == "enterprise" {
					targetGroupType = "enterprise"
				}
				if stringValue(obj["SecurityGroupName"]) == isolationSecurityGroupName &&
					stringValue(obj["Description"]) == isolationSecurityGroupDesc {
					if candidate != "" && attachedSet[candidate] {
						groupID = candidate
					}
				}
			}
		}
	}
	matchesTargetType := func(obj map[string]any) bool {
		sgType := strings.ToLower(strings.TrimSpace(stringValue(obj["SecurityGroupType"])))
		if targetGroupType == "enterprise" {
			return sgType == "enterprise"
		}
		return sgType == "" || sgType == "normal"
	}
	if groupID == "" {
		params := map[string]string{
			"RegionId":          account.RegionID,
			"VpcId":             vpcID,
			"SecurityGroupName": isolationSecurityGroupName,
			"MaxResults":        "100",
		}
		seenTokens := make(map[string]bool)
		for {
			res, err := c.call(ctx, account.AccessKeyID, secret, account.RegionID, host, "2014-05-26", "DescribeSecurityGroups", params)
			if err != nil {
				return "", false, wrapPermissionError("ecs:DescribeSecurityGroups", err)
			}
			for _, item := range nestedSlice(res, "SecurityGroups", "SecurityGroup") {
				obj, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if stringValue(obj["SecurityGroupName"]) == isolationSecurityGroupName &&
					stringValue(obj["Description"]) == isolationSecurityGroupDesc &&
					matchesTargetType(obj) {
					candidate := strings.TrimSpace(stringValue(obj["SecurityGroupId"]))
					if candidate == "" {
						continue
					}
					if attachedSet[candidate] {
						groupID = candidate
						break
					}
					if groupID == "" {
						groupID = candidate
					}
				}
			}
			if attachedSet[groupID] {
				break
			}
			token := strings.TrimSpace(stringValue(res["NextToken"]))
			if token == "" {
				break
			}
			if seenTokens[token] {
				return "", false, errors.New("aliyun DescribeSecurityGroups repeated NextToken")
			}
			seenTokens[token] = true
			params["NextToken"] = token
		}
	}
	if !prepare {
		return groupID, false, nil
	}
	if groupID == "" {
		createParams := map[string]string{
			"RegionId":          account.RegionID,
			"VpcId":             vpcID,
			"SecurityGroupName": isolationSecurityGroupName,
			"Description":       isolationSecurityGroupDesc,
			"ClientToken":       randomNonce(),
		}
		if targetGroupType == "enterprise" {
			createParams["SecurityGroupType"] = "enterprise"
		}
		created, err := c.call(ctx, account.AccessKeyID, secret, account.RegionID, host, "2014-05-26", "CreateSecurityGroup", createParams)
		if err != nil {
			return "", false, wrapPermissionError("ecs:CreateSecurityGroup", err)
		}
		groupID = strings.TrimSpace(stringValue(created["SecurityGroupId"]))
		if groupID == "" {
			return "", false, errors.New("CreateSecurityGroup returned empty SecurityGroupId")
		}
	}

	// Enforce Priority 1 full-drop rules for both ingress and egress (IPv6 required when PublicIPv6 exists).
	ipv6Protected := true
	for _, rule := range []struct {
		action     string
		params     map[string]string
		bestEffort bool
	}{
		{
			action: "AuthorizeSecurityGroup",
			params: map[string]string{
				"RegionId":        account.RegionID,
				"SecurityGroupId": groupID,
				"IpProtocol":      "all",
				"PortRange":       "-1/-1",
				"Policy":          "drop",
				"Priority":        "1",
				"NicType":         "intranet",
				"SourceCidrIp":    "0.0.0.0/0",
			},
		},
		{
			action: "AuthorizeSecurityGroupEgress",
			params: map[string]string{
				"RegionId":        account.RegionID,
				"SecurityGroupId": groupID,
				"IpProtocol":      "all",
				"PortRange":       "-1/-1",
				"Policy":          "drop",
				"Priority":        "1",
				"NicType":         "intranet",
				"DestCidrIp":      "0.0.0.0/0",
			},
		},
		{
			action:     "AuthorizeSecurityGroup",
			bestEffort: !requireIPv6,
			params: map[string]string{
				"RegionId":         account.RegionID,
				"SecurityGroupId":  groupID,
				"IpProtocol":       "all",
				"PortRange":        "-1/-1",
				"Policy":           "drop",
				"Priority":         "1",
				"NicType":          "intranet",
				"Ipv6SourceCidrIp": "::/0",
			},
		},
		{
			action:     "AuthorizeSecurityGroupEgress",
			bestEffort: !requireIPv6,
			params: map[string]string{
				"RegionId":        account.RegionID,
				"SecurityGroupId": groupID,
				"IpProtocol":      "all",
				"PortRange":       "-1/-1",
				"Policy":          "drop",
				"Priority":        "1",
				"NicType":         "intranet",
				"Ipv6DestCidrIp":  "::/0",
			},
		},
	} {
		if _, rErr := c.call(ctx, account.AccessKeyID, secret, account.RegionID, host, "2014-05-26", rule.action, rule.params); rErr != nil {
			if !isDuplicateError(rErr) {
				if !rule.bestEffort || IsPermissionError(rErr) {
					return "", false, wrapPermissionError("ecs:"+rule.action, rErr)
				}
				ipv6Protected = false
			}
		}
	}
	return groupID, ipv6Protected, nil
}

func isDuplicateError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "duplicate") || strings.Contains(lower, "already exists") || strings.Contains(lower, "already in")
}

func isInstanceSecurityGroupLimitError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "instancesecuritygrouplimitexceeded")
}

// IsInstanceNotFoundError reports whether an Aliyun API error indicates the
// target ECS instance itself no longer exists (as opposed to a missing security group).
func IsInstanceNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "invalidinstanceid.notfound") {
		return true
	}
	if strings.Contains(lower, "security group") || strings.Contains(lower, "securitygroupid") || strings.Contains(lower, "invalidsecuritygroup") {
		return false
	}
	return strings.Contains(lower, "instance") &&
		(strings.Contains(lower, "not found") ||
			strings.Contains(lower, "notfound") ||
			strings.Contains(lower, "does not exist"))
}

func IsNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "not found") ||
		strings.Contains(lower, "notfound") ||
		strings.Contains(lower, "does not exist") ||
		strings.Contains(lower, "not in") ||
		strings.Contains(lower, "not associated") ||
		strings.Contains(lower, "not belong") ||
		strings.Contains(lower, "notinsecuritygroup")
}
