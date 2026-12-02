package backupcloud

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeWebDAV is a minimal in-memory WebDAV server: files keyed by path.
type fakeWebDAV struct {
	mu    sync.Mutex
	files map[string][]byte
	dirs  map[string]bool
}

func newFakeWebDAV() *fakeWebDAV {
	return &fakeWebDAV{files: map[string][]byte{}, dirs: map[string]bool{"/": true}}
}

func (f *fakeWebDAV) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	switch r.Method {
	case "MKCOL":
		f.dirs[p] = true
		w.WriteHeader(http.StatusCreated)
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		f.files[p] = body
		w.WriteHeader(http.StatusCreated)
	case http.MethodGet:
		data, ok := f.files[p]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(data)
	case http.MethodDelete:
		delete(f.files, p)
		w.WriteHeader(http.StatusNoContent)
	case "PROPFIND":
		if !f.dirs[p] {
			if _, ok := f.files[p]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
		}
		var entries []string
		entries = append(entries, entryXML(p, true, 0))
		if r.Header.Get("Depth") == "1" {
			keys := make([]string, 0, len(f.files))
			for key := range f.files {
				if path.Dir(key) == strings.TrimSuffix(p, "/") || path.Dir(key)+"/" == p {
					keys = append(keys, key)
				}
			}
			sort.Strings(keys)
			for _, key := range keys {
				entries = append(entries, entryXML(key, false, len(f.files[key])))
			}
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprintf(w, `<?xml version="1.0"?><multistatus xmlns="DAV:">%s</multistatus>`, strings.Join(entries, ""))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func entryXML(href string, collection bool, size int) string {
	resource := "<resourcetype/>"
	if collection {
		resource = "<resourcetype><collection/></resourcetype>"
	}
	return fmt.Sprintf(`<response><href>%s</href><propstat><prop><getcontentlength>%d</getcontentlength><getlastmodified>%s</getlastmodified>%s</prop><status>HTTP/1.1 200 OK</status></propstat></response>`,
		href, size, time.Now().UTC().Format(http.TimeFormat), resource)
}

func TestWebDAVClientRoundTrip(t *testing.T) {
	fake := newFakeWebDAV()
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer server.Close()
	client := &Client{BaseURL: server.URL, Username: "u", Password: "p"}
	ctx := t.Context()

	if err := client.Test(ctx, "cdt-monitor"); err != nil {
		t.Fatal(err)
	}
	if err := client.Upload(ctx, "cdt-monitor", "cdt-monitor-backup-20260101-000000.zip", []byte("pack-a")); err != nil {
		t.Fatal(err)
	}
	if err := client.Upload(ctx, "cdt-monitor", "cdt-monitor-backup-20260102-000000.zip", []byte("pack-b")); err != nil {
		t.Fatal(err)
	}
	files, err := client.List(ctx, "cdt-monitor")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Name != "cdt-monitor-backup-20260102-000000.zip" {
		t.Fatalf("unexpected list: %+v", files)
	}
	data, err := client.Download(ctx, "cdt-monitor", "cdt-monitor-backup-20260101-000000.zip")
	if err != nil || string(data) != "pack-a" {
		t.Fatalf("download = %q, %v", data, err)
	}
	if err := client.Delete(ctx, "cdt-monitor", "cdt-monitor-backup-20260101-000000.zip"); err != nil {
		t.Fatal(err)
	}
	files, _ = client.List(ctx, "cdt-monitor")
	if len(files) != 1 {
		t.Fatalf("after delete list = %+v", files)
	}
}
