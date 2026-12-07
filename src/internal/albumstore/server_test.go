package albumstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// memory implements Store and Blobs. If gate is non-nil, Upload blocks on it
// after reading the whole body, to hold a photo in "processing".
type memory struct {
	mu        sync.Mutex
	albums    map[string]Album
	photos    map[string]Photo
	seqs      map[string]int64
	files     map[string][]byte
	gate      chan struct{}
	uploadErr error
}

func newMemory() *memory {
	return &memory{albums: map[string]Album{}, photos: map[string]Photo{}, seqs: map[string]int64{}, files: map[string][]byte{}}
}

func (m *memory) PutAlbum(_ context.Context, a Album) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, exists := m.albums[a.AlbumID]
	m.albums[a.AlbumID] = a
	return !exists, nil
}
func (m *memory) GetAlbum(_ context.Context, id string) (Album, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.albums[id]
	return a, ok, nil
}
func (m *memory) ListAlbums(context.Context) ([]Album, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Album
	for _, a := range m.albums {
		out = append(out, a)
	}
	return out, nil
}
func (m *memory) NextSeq(_ context.Context, id string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seqs[id]++
	return m.seqs[id], nil
}
func (m *memory) PutPhoto(_ context.Context, p Photo) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.photos[p.PhotoID] = p
	return nil
}
func (m *memory) GetPhoto(_ context.Context, albumID, id string) (Photo, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.photos[id]
	return p, ok && p.AlbumID == albumID, nil
}
func (m *memory) SetPhotoStatus(_ context.Context, id, status string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.photos[id]
	if ok {
		p.Status = status
		m.photos[id] = p
	}
	return ok, nil
}
func (m *memory) DeletePhoto(_ context.Context, albumID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.photos[id].AlbumID == albumID {
		delete(m.photos, id)
	}
	return nil
}
func (m *memory) Upload(_ context.Context, key, _ string, body io.Reader) error {
	if m.uploadErr != nil {
		return m.uploadErr
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if m.gate != nil {
		<-m.gate
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[key] = data
	return nil
}
func (m *memory) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.files, key)
	return nil
}
func (m *memory) URL(_ context.Context, key string, _ time.Duration) (string, error) {
	return "http://blobs/" + key, nil
}

func do(h http.Handler, method, path, contentType string, body io.Reader) (int, map[string]any) {
	r := httptest.NewRequest(method, path, body)
	r.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func form(field string, data []byte) (string, *bytes.Buffer) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile(field, "p.jpg")
	fw.Write(data)
	mw.Close()
	return mw.FormDataContentType(), &buf
}

func upload(h http.Handler, album string) (int, map[string]any) {
	ct, body := form("photo", []byte("image"))
	return do(h, "POST", "/albums/"+album+"/photos", ct, body)
}

func TestPhotoLifecycle(t *testing.T) {
	m := newMemory()
	m.gate = make(chan struct{})
	s := NewServer(m, m)
	h := s.Handler()

	code, res := upload(h, "a") // returns although storage is still blocked
	if code != 202 || res["status"] != "processing" || res["seq"] != 1.0 {
		t.Fatalf("upload: %d %v", code, res)
	}
	path := "/albums/a/photos/" + res["photo_id"].(string)
	code, res = do(h, "GET", path, "", nil)
	if _, hasURL := res["url"]; code != 200 || res["status"] != "processing" || res["seq"] != 1.0 || hasURL {
		t.Fatalf("while processing: %d %v", code, res)
	}
	close(m.gate)
	s.Wait()
	if _, res = do(h, "GET", path, "", nil); res["status"] != "completed" || res["url"] == nil || res["seq"] != 1.0 {
		t.Fatalf("after processing: %v", res)
	}
	if code, _ = do(h, "GET", strings.Replace(path, "/a/", "/b/", 1), "", nil); code != 404 {
		t.Fatalf("photo visible through another album: %d", code)
	}
	for range 2 { // deleting twice is fine
		if code, _ = do(h, "DELETE", path, "", nil); code != 204 {
			t.Fatalf("delete: %d", code)
		}
	}
	if code, _ = do(h, "GET", path, "", nil); code != 404 || len(m.files) != 0 {
		t.Fatalf("after delete: %d, %d files left", code, len(m.files))
	}
}

func TestDeleteWhileProcessingLeavesNothing(t *testing.T) {
	m := newMemory()
	m.gate = make(chan struct{})
	s := NewServer(m, m)
	h := s.Handler()
	_, res := upload(h, "a")
	if code, _ := do(h, "DELETE", "/albums/a/photos/"+res["photo_id"].(string), "", nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	close(m.gate) // the file lands in storage after the delete
	s.Wait()
	if len(m.photos) != 0 || len(m.files) != 0 {
		t.Fatalf("deleted photo came back: %v, %d files", m.photos, len(m.files))
	}
}

func TestRejectedUploadsUseNoSeq(t *testing.T) {
	m := newMemory()
	s := NewServer(m, m)
	h := s.Handler()

	wrongField, b1 := form("file", []byte("x"))
	empty, b2 := form("photo", nil)
	truncated, b3 := form("photo", bytes.Repeat([]byte("x"), 1<<20))
	b3.Truncate(500 << 10)
	for name, c := range map[string]struct {
		ct   string
		body io.Reader
	}{
		"wrong field": {wrongField, b1}, "empty": {empty, b2}, "truncated": {truncated, b3},
		"not multipart": {"application/json", strings.NewReader("{}")},
	} {
		if code, res := do(h, "POST", "/albums/a/photos", c.ct, c.body); code != 400 || res["error"] == nil {
			t.Errorf("%s: %d %v", name, code, res)
		}
	}
	if _, res := upload(h, "a"); res["seq"] != 1.0 {
		t.Errorf("first valid photo got seq %v", res["seq"])
	}
	s.Wait()
	if len(m.files) != 1 {
		t.Errorf("%d files stored, want 1", len(m.files))
	}
}

func TestStorageFailureDoesNotHang(t *testing.T) {
	m := newMemory()
	m.uploadErr = errors.New("boom")
	s := NewServer(m, m)
	if code, _ := upload(s.Handler(), "a"); code != 503 {
		t.Fatalf("got %d", code)
	}
	s.Wait()
}

func TestAbandonedPhotoReportsFailed(t *testing.T) {
	m := newMemory()
	m.photos["p"] = Photo{PhotoID: "p", AlbumID: "a", Seq: 1, Status: StatusProcessing, CreatedAt: time.Now().Add(-time.Hour).Unix()}
	if _, res := do(NewServer(m, m).Handler(), "GET", "/albums/a/photos/p", "", nil); res["status"] != "failed" {
		t.Fatalf("got %v", res)
	}
}

// Every GET /albums must include an album whose PUT finished before it began,
// even though concurrent lists share one scan.
func TestListSeesOwnWrites(t *testing.T) {
	m := newMemory()
	h := NewServer(m, m).Handler()
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Go(func() {
			id := fmt.Sprintf("album-%d", i)
			do(h, "PUT", "/albums/"+id, "application/json", strings.NewReader(`{"title":"t"}`))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/albums", nil))
			if !strings.Contains(w.Body.String(), `"`+id+`"`) {
				t.Errorf("%s missing from list", id)
			}
		})
	}
	wg.Wait()
}
