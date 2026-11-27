package backupcloud

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/jlaffaye/ftp"
)

// ftpTarget implements Target over FTP using github.com/jlaffaye/ftp.
// Each operation opens its own connection: backups are infrequent and
// this keeps failure handling simple and stateless.
type ftpTarget struct {
	host     string
	dir      string
	username string
	password string
}

func (t *ftpTarget) connect(ctx context.Context) (*ftp.ServerConn, error) {
	host := t.host
	if !strings.Contains(host, ":") {
		host += ":21"
	}
	conn, err := ftp.Dial(host, ftp.DialWithTimeout(30*time.Second), ftp.DialWithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("FTP 连接失败: %w", err)
	}
	if err := conn.Login(t.username, t.password); err != nil {
		conn.Quit()
		return nil, fmt.Errorf("FTP 登录失败: %w", err)
	}
	return conn, nil
}

// ensureDir creates the target directory level by level and enters it.
func (t *ftpTarget) ensureDir(conn *ftp.ServerConn) error {
	current, err := conn.CurrentDir()
	if err != nil {
		return err
	}
	for _, segment := range strings.Split(strings.Trim(t.dir, "/"), "/") {
		if segment == "" {
			continue
		}
		if err := conn.ChangeDir(segment); err != nil {
			if err := conn.MakeDir(segment); err != nil {
				return fmt.Errorf("创建 FTP 目录失败: %w", err)
			}
			if err := conn.ChangeDir(segment); err != nil {
				return err
			}
		}
	}
	_ = current
	return nil
}

func (t *ftpTarget) Test(ctx context.Context) error {
	conn, err := t.connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Quit()
	if err := t.ensureDir(conn); err != nil {
		return err
	}
	_, err = conn.List(".")
	return err
}

func (t *ftpTarget) Upload(ctx context.Context, name string, data []byte) error {
	conn, err := t.connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Quit()
	if err := t.ensureDir(conn); err != nil {
		return err
	}
	if err := conn.Stor(name, bytes.NewReader(data)); err != nil {
		return fmt.Errorf("FTP 上传失败: %w", err)
	}
	return nil
}

func (t *ftpTarget) List(ctx context.Context) ([]RemoteFile, error) {
	conn, err := t.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Quit()
	if err := t.ensureDir(conn); err != nil {
		return nil, err
	}
	entries, err := conn.List(".")
	if err != nil {
		return nil, fmt.Errorf("读取 FTP 目录失败: %w", err)
	}
	files := []RemoteFile{}
	for _, entry := range entries {
		if entry.Type != ftp.EntryTypeFile {
			continue
		}
		files = append(files, RemoteFile{Name: entry.Name, Size: int64(entry.Size), Modified: entry.Time})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name > files[j].Name })
	return files, nil
}

func (t *ftpTarget) Download(ctx context.Context, name string) ([]byte, error) {
	conn, err := t.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Quit()
	if err := t.ensureDir(conn); err != nil {
		return nil, err
	}
	resp, err := conn.Retr(name)
	if err != nil {
		return nil, fmt.Errorf("FTP 下载失败: %w", err)
	}
	defer resp.Close()
	return io.ReadAll(io.LimitReader(resp, maxRemoteBackupSize+1))
}

func (t *ftpTarget) Delete(ctx context.Context, name string) error {
	conn, err := t.connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Quit()
	if err := t.ensureDir(conn); err != nil {
		return err
	}
	if err := conn.Delete(path.Base(name)); err != nil {
		return fmt.Errorf("删除 FTP 文件失败: %w", err)
	}
	return nil
}
