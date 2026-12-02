package backupcloud

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

// fakeFTP is a minimal in-process FTP server (PASV only) for tests.
type fakeFTP struct {
	mu    sync.Mutex
	files map[string][]byte
	dirs  map[string]bool
	addr  string
}

func newFakeFTP(t *testing.T) *fakeFTP {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeFTP{files: map[string][]byte{}, dirs: map[string]bool{"/": true}, addr: listener.Addr().String()}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go fake.serve(conn)
		}
	}()
	t.Cleanup(func() { listener.Close() })
	return fake
}

func (f *fakeFTP) serve(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	cwd := "/"
	var dataListener net.Listener
	send := func(format string, args ...any) { fmt.Fprintf(conn, format+"\r\n", args...) }
	acceptData := func() net.Conn {
		if dataListener == nil {
			return nil
		}
		defer dataListener.Close()
		if tcp, ok := dataListener.(*net.TCPListener); ok {
			tcp.SetDeadline(time.Now().Add(5 * time.Second))
		}
		data, err := dataListener.Accept()
		if err != nil {
			return nil
		}
		return data
	}
	send("220 fake ftp ready")
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		parts := strings.SplitN(strings.TrimRight(line, "\r\n"), " ", 2)
		command := strings.ToUpper(parts[0])
		argument := ""
		if len(parts) == 2 {
			argument = parts[1]
		}
		switch command {
		case "USER":
			send("331 password required")
		case "PASS":
			send("230 logged in")
		case "FEAT", "MLSD":
			send("500 not supported")
		case "SYST":
			send("215 UNIX Type: L8")
		case "TYPE", "OPTS", "NOOP":
			send("200 ok")
		case "PWD":
			send("257 \"%s\" is the current directory", cwd)
		case "CWD":
			next := argument
			if !strings.HasPrefix(next, "/") {
				next = strings.TrimSuffix(cwd, "/") + "/" + next
			}
			f.mu.Lock()
			exists := f.dirs[next]
			f.mu.Unlock()
			if exists {
				cwd = next
				send("250 ok")
			} else {
				send("550 no such directory")
			}
		case "MKD":
			dir := argument
			if !strings.HasPrefix(dir, "/") {
				dir = strings.TrimSuffix(cwd, "/") + "/" + dir
			}
			f.mu.Lock()
			f.dirs[dir] = true
			f.mu.Unlock()
			send("257 created")
		case "PASV":
			dataListener, err = net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				send("425 cannot open")
				continue
			}
			port := dataListener.Addr().(*net.TCPAddr).Port
			send("227 Entering Passive Mode (127,0,0,1,%d,%d)", port/256, port%256)
		case "STOR":
			send("150 opening data")
			data := acceptData()
			if data == nil {
				send("425 no data connection")
				continue
			}
			body, _ := io.ReadAll(data)
			data.Close()
			f.mu.Lock()
			f.files[strings.TrimSuffix(cwd, "/")+"/"+argument] = body
			f.mu.Unlock()
			send("226 done")
		case "RETR":
			f.mu.Lock()
			body, ok := f.files[strings.TrimSuffix(cwd, "/")+"/"+argument]
			f.mu.Unlock()
			if !ok {
				send("550 no such file")
				continue
			}
			send("150 opening data")
			data := acceptData()
			if data == nil {
				send("425 no data connection")
				continue
			}
			data.Write(body)
			data.Close()
			send("226 done")
		case "LIST":
			send("150 opening data")
			data := acceptData()
			if data == nil {
				send("425 no data connection")
				continue
			}
			f.mu.Lock()
			names := []string{}
			for name := range f.files {
				if strings.HasPrefix(name, strings.TrimSuffix(cwd, "/")+"/") && !strings.Contains(strings.TrimPrefix(name, strings.TrimSuffix(cwd, "/")+"/"), "/") {
					names = append(names, name)
				}
			}
			for _, name := range names {
				base := name[strings.LastIndex(name, "/")+1:]
				fmt.Fprintf(data, "-rw-r--r-- 1 owner group %d %s %s\r\n", len(f.files[name]), time.Now().Format("Jan 02 15:04"), base)
			}
			f.mu.Unlock()
			data.Close()
			send("226 done")
		case "DELE":
			f.mu.Lock()
			delete(f.files, strings.TrimSuffix(cwd, "/")+"/"+argument)
			f.mu.Unlock()
			send("250 deleted")
		case "QUIT":
			send("221 bye")
			return
		default:
			send("500 unknown command " + command)
		}
		_ = strconv.Itoa
	}
}

func TestFTPTargetRoundTrip(t *testing.T) {
	fake := newFakeFTP(t)
	target := &ftpTarget{host: fake.addr, dir: "cdt-monitor", username: "u", password: "p"}
	ctx := t.Context()
	if err := target.Test(ctx); err != nil {
		t.Fatal(err)
	}
	if err := target.Upload(ctx, "cdt-monitor-backup-20260101-000000.zip", []byte("pack-a")); err != nil {
		t.Fatal(err)
	}
	if err := target.Upload(ctx, "cdt-monitor-backup-20260102-000000.zip", []byte("pack-b")); err != nil {
		t.Fatal(err)
	}
	files, err := target.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Name != "cdt-monitor-backup-20260102-000000.zip" {
		t.Fatalf("unexpected list: %+v", files)
	}
	data, err := target.Download(ctx, "cdt-monitor-backup-20260101-000000.zip")
	if err != nil || string(data) != "pack-a" {
		t.Fatalf("download = %q, %v", data, err)
	}
	if err := target.Delete(ctx, "cdt-monitor-backup-20260101-000000.zip"); err != nil {
		t.Fatal(err)
	}
	files, _ = target.List(ctx)
	if len(files) != 1 {
		t.Fatalf("after delete: %+v", files)
	}
}

func TestServiceFTPUploadAndPrune(t *testing.T) {
	fake := newFakeFTP(t)
	ctx := t.Context()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	config := domain.Config{
		AdminPassword:    "service-password",
		TrafficThreshold: 95, ShutdownMode: "KeepCharging", ThresholdAction: "stop_and_notify", APIInterval: 600, Timezone: "Asia/Shanghai",
		Backup: domain.BackupConfig{
			FTPEnabled: true, FTPHost: fake.addr, FTPDir: "cdt-monitor",
			FTPUsername: "u", FTPPassword: "p", Retention: 2,
		},
	}
	if err := st.Setup(ctx, config); err != nil {
		t.Fatal(err)
	}
	loaded, err := st.GetConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Backup.FTPPassword != "p" || loaded.Backup.FTPHost != fake.addr {
		t.Fatalf("ftp config round-trip failed: %+v", loaded.Backup)
	}
	service := New(st, nil, "v-test")
	for i := 0; i < 3; i++ {
		if _, err := service.UploadTo(ctx, "ftp"); err != nil {
			t.Fatal(err)
		}
	}
	files, err := service.ListRemote(ctx, "ftp")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("ftp retention kept %d, want 2", len(files))
	}
	done, err := service.UploadAll(ctx)
	if err != nil || len(done) != 1 || !strings.HasPrefix(done[0], "ftp:") {
		t.Fatalf("UploadAll = %v, %v", done, err)
	}
}
