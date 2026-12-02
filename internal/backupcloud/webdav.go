// Package backupcloud implements the minimal WebDAV client and the
// scheduled/manual cloud-backup service for CDT-Monitor. It uses only
// the standard library: PROPFIND, MKCOL, PUT, GET and DELETE with
// Basic Auth, which covers Nextcloud, Synology, Apache mod_dav and
// similar servers.
package backupcloud

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"
)

const maxRemoteBackupSize = 64 << 20

// Client is a tiny WebDAV client bound to one base URL and credential.
type Client struct {
	BaseURL  string
	Username string
	Password string
	HTTP     *http.Client
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 60 * time.Second}
}

// remoteURL joins base + dir + name, escaping each segment. The base
// URL itself may already contain a path prefix (e.g. /dav/files/user).
func (c *Client) remoteURL(dir, name string) (string, error) {
	base, err := url.Parse(strings.TrimSuffix(c.BaseURL, "/"))
	if err != nil {
		return "", fmt.Errorf("WebDAV 地址无效: %w", err)
	}
	if base.Scheme != "http" && base.Scheme != "https" {
		return "", fmt.Errorf("WebDAV 地址必须以 http:// 或 https:// 开头")
	}
	segments := []string{strings.Trim(base.Path, "/")}
	for _, segment := range strings.Split(strings.Trim(dir, "/"), "/") {
		if segment != "" {
			segments = append(segments, segment)
		}
	}
	if name != "" {
		segments = append(segments, name)
	}
	escaped := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment != "" {
			escaped = append(escaped, url.PathEscape(segment))
		}
	}
	base.Path = "/" + strings.Join(escaped, "/")
	base.RawPath = ""
	return base.String(), nil
}

func (c *Client) request(ctx context.Context, method, dir, name string, body io.Reader, headers map[string]string) (*http.Response, error) {
	target, err := c.remoteURL(dir, name)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	if c.Username != "" {
		req.SetBasicAuth(c.Username, c.Password)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	return c.httpClient().Do(req)
}

func drainClose(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
}

// EnsureDir creates the remote directory when missing. Existing dirs
// (405 from MKCOL) and parent-exists races (409) count as success.
func (c *Client) EnsureDir(ctx context.Context, dir string) error {
	resp, err := c.request(ctx, "MKCOL", dir, "", nil, nil)
	if err != nil {
		return err
	}
	defer drainClose(resp)
	switch resp.StatusCode {
	case http.StatusCreated, http.StatusOK, http.StatusMethodNotAllowed, http.StatusConflict:
		return nil
	case http.StatusNotFound:
		return fmt.Errorf("WebDAV 上级目录不存在，请检查地址与目录")
	default:
		return fmt.Errorf("创建远程目录失败（HTTP %d）", resp.StatusCode)
	}
}

// Test verifies credentials and directory access with a PROPFIND,
// creating the directory first when it does not exist yet.
func (c *Client) Test(ctx context.Context, dir string) error {
	resp, err := c.request(ctx, "PROPFIND", dir, "", strings.NewReader(propfindBody), map[string]string{"Depth": "0", "Content-Type": "application/xml"})
	if err != nil {
		return err
	}
	status := resp.StatusCode
	drainClose(resp)
	if status == http.StatusNotFound {
		if err := c.EnsureDir(ctx, dir); err != nil {
			return err
		}
		return c.Test(ctx, dir)
	}
	if status != http.StatusMultiStatus && status != http.StatusOK {
		return fmt.Errorf("WebDAV 连接失败（HTTP %d），请检查地址与凭据", status)
	}
	return nil
}

const propfindBody = `<?xml version="1.0" encoding="utf-8"?><propfind xmlns="DAV:"><prop><displayname/><getcontentlength/><getlastmodified/><resourcetype/></prop></propfind>`

// Upload writes data as dir/name, creating the directory when needed.
func (c *Client) Upload(ctx context.Context, dir, name string, data []byte) error {
	if err := c.EnsureDir(ctx, dir); err != nil {
		return err
	}
	resp, err := c.request(ctx, http.MethodPut, dir, name, strings.NewReader(string(data)), map[string]string{"Content-Type": "application/zip"})
	if err != nil {
		return err
	}
	defer drainClose(resp)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("上传失败（HTTP %d）", resp.StatusCode)
	}
	return nil
}

// RemoteFile describes one entry in a WebDAV directory listing.
type RemoteFile struct {
	Name     string    `json:"name"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

type propfindResponse struct {
	XMLName xml.Name `xml:"multistatus"`
	Entries []struct {
		Href string `xml:"href"`
		Prop struct {
			Length   int64  `xml:"getcontentlength"`
			Modified string `xml:"getlastmodified"`
			Resource struct {
				Collection *struct{} `xml:"collection"`
			} `xml:"resourcetype"`
		} `xml:"propstat>prop"`
	} `xml:"response"`
}

// List returns the files (not subdirectories) inside dir, newest first.
func (c *Client) List(ctx context.Context, dir string) ([]RemoteFile, error) {
	resp, err := c.request(ctx, "PROPFIND", dir, "", strings.NewReader(propfindBody), map[string]string{"Depth": "1", "Content-Type": "application/xml"})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return []RemoteFile{}, nil
	}
	if resp.StatusCode != http.StatusMultiStatus && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("读取远程目录失败（HTTP %d）", resp.StatusCode)
	}
	var parsed propfindResponse
	if err := xml.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("解析远程目录失败: %w", err)
	}
	files := []RemoteFile{}
	for _, entry := range parsed.Entries {
		if entry.Prop.Resource.Collection != nil {
			continue
		}
		href, err := url.PathUnescape(entry.Href)
		if err != nil {
			continue
		}
		name := path.Base(href)
		if name == "" || name == "." || name == "/" {
			continue
		}
		modified, _ := http.ParseTime(entry.Prop.Modified)
		files = append(files, RemoteFile{Name: name, Size: entry.Prop.Length, Modified: modified})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name > files[j].Name })
	return files, nil
}

// Download fetches dir/name fully into memory (size-capped).
func (c *Client) Download(ctx context.Context, dir, name string) ([]byte, error) {
	resp, err := c.request(ctx, http.MethodGet, dir, name, nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载失败（HTTP %d）", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxRemoteBackupSize+1))
}

// Delete removes dir/name; a missing file counts as success.
func (c *Client) Delete(ctx context.Context, dir, name string) error {
	resp, err := c.request(ctx, http.MethodDelete, dir, name, nil, nil)
	if err != nil {
		return err
	}
	defer drainClose(resp)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("删除远程文件失败（HTTP %d）", resp.StatusCode)
	}
	return nil
}

// webdavTarget adapts Client to the Target interface with a fixed dir.
type webdavTarget struct {
	client *Client
	dir    string
}

func (t *webdavTarget) Test(ctx context.Context) error { return t.client.Test(ctx, t.dir) }
func (t *webdavTarget) Upload(ctx context.Context, name string, data []byte) error {
	return t.client.Upload(ctx, t.dir, name, data)
}
func (t *webdavTarget) List(ctx context.Context) ([]RemoteFile, error) {
	return t.client.List(ctx, t.dir)
}
func (t *webdavTarget) Download(ctx context.Context, name string) ([]byte, error) {
	return t.client.Download(ctx, t.dir, name)
}
func (t *webdavTarget) Delete(ctx context.Context, name string) error {
	return t.client.Delete(ctx, t.dir, name)
}
