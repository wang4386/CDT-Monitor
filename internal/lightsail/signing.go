package lightsail

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
)

// signedRequest 一次签名产出的、可直接用于 HTTP 请求的材料。
type signedRequest struct {
	URL     string
	Headers [][2]string
	Body    string
}

// signingParts 暴露给测试逐字节断言每一步。
type signingParts struct {
	CanonicalRequest string
	StringToSign     string
	Signature        string
	SignedHeaders    string
	AmzDate          string
	CredentialScope  string
	Authorization    string
}

// signV4 生成 AWS Signature Version 4 签名。
//
//   - method：POST
//   - path：Lightsail 固定 /，不做二次编码
//   - query：Lightsail 无参数时为空串
//   - headers：需要参与签名的头（大小写不敏感，内部会归一化为小写）
//   - payload：原始 body 字节，payload hash 必须对它计算
func signV4(
	method, path, query string,
	headers [][2]string,
	payload []byte,
	accessKeyID, secretAccessKey, region, service, amzDate string,
) signingParts {
	// 1) 规范头：名小写、值 trim + 折叠连续空格、按名排序
	canonical := make([][2]string, 0, len(headers))
	for _, header := range headers {
		name := strings.ToLower(strings.TrimSpace(header[0]))
		value := strings.Join(strings.Fields(header[1]), " ")
		canonical = append(canonical, [2]string{name, value})
	}
	sort.SliceStable(canonical, func(i, j int) bool { return canonical[i][0] < canonical[j][0] })

	names := make([]string, 0, len(canonical))
	var canonicalHeaders strings.Builder
	for _, pair := range canonical {
		names = append(names, pair[0])
		canonicalHeaders.WriteString(pair[0])
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(pair[1])
		canonicalHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(names, ";")
	payloadHash := hexSHA256(payload)

	// 2) 规范请求：canonical headers 以换行结尾，随后是空行、signed headers、payload hash
	canonicalRequest := strings.Join([]string{
		method,
		path,
		canonicalQuery(query),
		canonicalHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	// 3) 待签字符串
	date := amzDate
	if len(date) > 8 {
		date = date[:8]
	}
	credentialScope := date + "/" + region + "/" + service + "/aws4_request"
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + credentialScope + "\n" + hexSHA256([]byte(canonicalRequest))

	// 4) 派生签名密钥并签名
	kDate := hmacSHA256([]byte("AWS4"+secretAccessKey), date)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	authorization := "AWS4-HMAC-SHA256 Credential=" + accessKeyID + "/" + credentialScope +
		", SignedHeaders=" + signedHeaders + ", Signature=" + signature

	return signingParts{
		CanonicalRequest: canonicalRequest,
		StringToSign:     stringToSign,
		Signature:        signature,
		SignedHeaders:    signedHeaders,
		AmzDate:          amzDate,
		CredentialScope:  credentialScope,
		Authorization:    authorization,
	}
}

// canonicalQuery 按名排序并做 RFC3986 编码；空串直接返回空串。
func canonicalQuery(query string) string {
	if query == "" {
		return ""
	}
	pairs := [][2]string{}
	for _, part := range strings.Split(query, "&") {
		key, value, found := strings.Cut(part, "=")
		if !found {
			value = ""
		}
		pairs = append(pairs, [2]string{uriEncode(unescape(key)), uriEncode(unescape(value))})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i][0] != pairs[j][0] {
			return pairs[i][0] < pairs[j][0]
		}
		return pairs[i][1] < pairs[j][1]
	})
	encoded := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		encoded = append(encoded, pair[0]+"="+pair[1])
	}
	return strings.Join(encoded, "&")
}

// uriEncode 按 AWS 要求编码（保留 A-Za-z0-9-_.~）。
func uriEncode(input string) string {
	const hexDigits = "0123456789ABCDEF"
	var out strings.Builder
	out.Grow(len(input))
	for i := 0; i < len(input); i++ {
		b := input[i]
		switch {
		case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z', b >= '0' && b <= '9', b == '-', b == '_', b == '.', b == '~':
			out.WriteByte(b)
		default:
			out.WriteByte('%')
			out.WriteByte(hexDigits[b>>4])
			out.WriteByte(hexDigits[b&0xF])
		}
	}
	return out.String()
}

func unescape(value string) string {
	// 仅用于把调用方传入的查询串还原为标准形式；Lightsail 不使用查询参数。
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] == '%' && i+2 < len(value) {
			hi, ok1 := fromHex(value[i+1])
			lo, ok2 := fromHex(value[i+2])
			if ok1 && ok2 {
				out.WriteByte(hi<<4 | lo)
				i += 2
				continue
			}
		}
		if value[i] == '+' {
			out.WriteByte(' ')
			continue
		}
		out.WriteByte(value[i])
	}
	return out.String()
}

func fromHex(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

func hmacSHA256(key []byte, message string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(message))
	return mac.Sum(nil)
}

func hexSHA256(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}
