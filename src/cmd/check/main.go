// Command check runs the album store contract against a live service, then
// (with -load) approximations of the ChaosArena load scenarios. The real load
// shapes are unpublished, so use the latencies to compare your own builds, not
// to predict a score.
//
//	go run ./cmd/check -url http://localhost:18080 -load
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

var (
	base   = flag.String("url", "http://localhost:18080", "service base URL")
	load   = flag.Bool("load", false, "also run load scenarios")
	conc   = flag.Int("c", 50, "load concurrency")
	large  = flag.Int("large-mb", 50, "file size for the large upload scenario")
	client = &http.Client{Timeout: 3 * time.Minute, Transport: &http.Transport{MaxIdleConnsPerHost: 512}}
	failed bool
)

type photo struct {
	PhotoID string `json:"photo_id"`
	AlbumID string `json:"album_id"`
	Seq     int    `json:"seq"`
	Status  string `json:"status"`
	URL     string `json:"url"`
}

func call(method, path, contentType string, body io.Reader, out any) (int, error) {
	req, err := http.NewRequest(method, *base+path, body)
	if err != nil {
		return 0, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, err
	}
	if len(data) > 0 && !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		return res.StatusCode, fmt.Errorf("%s %s: content type %q", method, path, res.Header.Get("Content-Type"))
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return res.StatusCode, fmt.Errorf("%s %s: status %d: %w", method, path, res.StatusCode, err)
		}
	}
	return res.StatusCode, nil
}

func expect(method, path string, want int, out any) error {
	got, err := call(method, path, "", nil, out)
	if err == nil && got != want {
		err = fmt.Errorf("%s %s: status %d, want %d", method, path, got, want)
	}
	return err
}

func putAlbum(id string) (map[string]string, error) {
	album := map[string]string{"album_id": id, "title": "Trip é ✈", "description": "d", "owner": "o@example.com"}
	body, _ := json.Marshal(album)
	var got map[string]string
	code, err := call("PUT", "/albums/"+id, "application/json", bytes.NewReader(body), &got)
	if err == nil && (code != 200 && code != 201 || fmt.Sprint(got) != fmt.Sprint(album)) {
		err = fmt.Errorf("PUT album: status %d, body %v", code, got)
	}
	return album, err
}

func post(album string, data []byte) (photo, error) {
	var head bytes.Buffer
	mw := multipart.NewWriter(&head)
	mw.CreateFormFile("photo", "p.jpg")
	tail := "\r\n--" + mw.Boundary() + "--\r\n"
	var p photo
	code, err := call("POST", "/albums/"+album+"/photos", mw.FormDataContentType(),
		io.MultiReader(&head, bytes.NewReader(data), strings.NewReader(tail)), &p)
	if err == nil && (code != 202 || p.Status != "processing" || p.Seq < 1 || p.PhotoID == "") {
		err = fmt.Errorf("POST photo: status %d, body %+v", code, p)
	}
	return p, err
}

func waitCompleted(album string, accepted photo) (photo, error) {
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var p photo
		if err := expect("GET", "/albums/"+album+"/photos/"+accepted.PhotoID, 200, &p); err != nil {
			return p, err
		}
		if p.Seq != accepted.Seq || p.AlbumID != album {
			return p, fmt.Errorf("photo changed: accepted %+v, got %+v", accepted, p)
		}
		switch p.Status {
		case "completed":
			return p, nil
		case "failed":
			return p, fmt.Errorf("photo %s failed", p.PhotoID)
		}
	}
	return photo{}, fmt.Errorf("photo %s never completed", accepted.PhotoID)
}

func fetch(url string) (int, []byte, error) {
	res, err := client.Get(url)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	return res.StatusCode, data, err
}

func deleteAndVerify(album string, p photo) error {
	path := "/albums/" + album + "/photos/" + p.PhotoID
	start := time.Now()
	if err := expect("DELETE", path, 204, nil); err != nil {
		return err
	}
	if d := time.Since(start); d > 5*time.Second {
		return fmt.Errorf("delete took %v", d)
	}
	if err := expect("GET", path, 404, nil); err != nil {
		return err
	}
	if p.URL != "" {
		if code, _, err := fetch(p.URL); err != nil || code == 200 {
			return fmt.Errorf("file after delete: status %d, err %v", code, err)
		}
	}
	return nil
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func report(name string, err error) {
	if err != nil {
		failed = true
		fmt.Printf("FAIL  %-34s %v\n", name, err)
		return
	}
	fmt.Printf("ok    %s\n", name)
}

// parallel runs n calls of f, at most c at once, and returns the first error.
func parallel(n, c int, f func(i int) error) error {
	sem, errs := make(chan struct{}, c), make(chan error, n)
	var wg sync.WaitGroup
	for i := range n {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if err := f(i); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	return <-errs
}

func correctness() {
	var health map[string]any
	err := expect("GET", "/health", 200, &health)
	if err == nil && health["status"] != "ok" {
		err = fmt.Errorf("body %v", health)
	}
	report("health", err)

	album := uuid.NewString()
	report("album create, update, read", func() error {
		for range 2 {
			if _, err := putAlbum(album); err != nil {
				return err
			}
		}
		want, _ := putAlbum(album)
		var got map[string]string
		if err := expect("GET", "/albums/"+album, 200, &got); err != nil {
			return err
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			return fmt.Errorf("got %v, want %v", got, want)
		}
		return expect("GET", "/albums/"+uuid.NewString(), 404, nil)
	}())

	// 20 MB exercises the multipart S3 path, 100 KB the single-request path.
	for _, size := range []int{100 << 10, 20 << 20} {
		report(fmt.Sprintf("upload, fetch, delete (%d KB)", size>>10), func() error {
			data := randomBytes(size)
			p, err := post(album, data)
			if err != nil {
				return err
			}
			if p, err = waitCompleted(album, p); err != nil {
				return err
			}
			code, got, err := fetch(p.URL)
			if err != nil || code != 200 || !bytes.Equal(got, data) {
				return fmt.Errorf("fetch url: status %d, %d bytes of %d, err %v", code, len(got), len(data), err)
			}
			return deleteAndVerify(album, p)
		}())
	}

	report("delete right after 202 (x30)", parallel(30, 30, func(int) error {
		p, err := post(album, randomBytes(1<<20))
		if err != nil {
			return err
		}
		if err := deleteAndVerify(album, p); err != nil {
			return err
		}
		time.Sleep(time.Second) // a resurrected photo would show up by now
		return expect("GET", "/albums/"+album+"/photos/"+p.PhotoID, 404, nil)
	}))
	report("repeated and unknown deletes", func() error {
		path := "/albums/" + album + "/photos/" + uuid.NewString()
		return parallel(10, 10, func(int) error { return expect("DELETE", path, 204, nil) })
	}())

	report("seq 1..40 per album, concurrent", func() error {
		albums := []string{uuid.NewString(), uuid.NewString()}
		for _, id := range albums {
			if _, err := putAlbum(id); err != nil {
				return err
			}
		}
		var mu sync.Mutex
		seqs := map[string][]int{}
		if err := parallel(80, 40, func(i int) error {
			id := albums[i%2]
			p, err := post(id, randomBytes(1<<10))
			mu.Lock()
			seqs[id] = append(seqs[id], p.Seq)
			mu.Unlock()
			return err
		}); err != nil {
			return err
		}
		for _, got := range seqs {
			slices.Sort(got)
			for i, seq := range got {
				if seq != i+1 {
					return fmt.Errorf("sequence %v", got)
				}
			}
		}
		return nil
	}())

	report("list has every album, once", func() error {
		ids := make([]string, 300)
		if err := parallel(len(ids), 50, func(i int) error {
			ids[i] = uuid.NewString()
			_, err := putAlbum(ids[i])
			return err
		}); err != nil {
			return err
		}
		var list []map[string]string
		if err := expect("GET", "/albums", 200, &list); err != nil {
			return err
		}
		seen := map[string]int{}
		for _, a := range list {
			seen[a["album_id"]]++
		}
		for _, id := range append(ids, album) {
			if seen[id] != 1 {
				return fmt.Errorf("album %s listed %d times among %d", id, seen[id], len(list))
			}
		}
		return nil
	}())
}

type latencies struct {
	mu sync.Mutex
	d  []time.Duration
}

func (l *latencies) since(start time.Time) {
	l.mu.Lock()
	l.d = append(l.d, time.Since(start))
	l.mu.Unlock()
}

func (l *latencies) print(name string) {
	if len(l.d) == 0 {
		return
	}
	slices.Sort(l.d)
	at := func(q float64) time.Duration { return l.d[int(q*float64(len(l.d)-1))].Round(time.Millisecond) }
	fmt.Printf("      %-28s n=%-5d p50=%-8v p95=%-8v p99=%v\n", name, len(l.d), at(.5), at(.95), at(.99))
}

func loadTests() {
	fmt.Printf("\nLoad (concurrency %d)\n", *conc)
	album := uuid.NewString()
	_, err := putAlbum(album)
	report("load setup", err)

	uploads := func(n, c, size int) (accept, complete *latencies, err error) {
		accept, complete = &latencies{}, &latencies{}
		data := randomBytes(size)
		err = parallel(n, c, func(int) error {
			start := time.Now()
			p, err := post(album, data)
			if err != nil {
				return err
			}
			accept.since(start)
			if _, err = waitCompleted(album, p); err == nil {
				complete.since(start)
			}
			return err
		})
		return
	}
	metadata := func(n int) (*latencies, error) {
		l := &latencies{}
		return l, parallel(n, *conc, func(i int) error {
			start := time.Now()
			var err error
			if i%2 == 0 {
				_, err = putAlbum(uuid.NewString())
			} else {
				err = expect("GET", "/albums/"+album, 200, nil)
			}
			l.since(start)
			return err
		})
	}

	creates := &latencies{}
	err = parallel(2000, *conc, func(int) error {
		start := time.Now()
		_, err := putAlbum(uuid.NewString())
		creates.since(start)
		return err
	})
	report("concurrent creates", err)
	creates.print("PUT")

	_, complete, err := uploads(500, *conc, 500<<10)
	report("concurrent uploads (500 KB)", err)
	complete.print("POST to completed")

	meta, err := metadata(2000)
	report("mixed metadata", err)
	meta.print("GET/PUT")

	var wg sync.WaitGroup
	var upErr error
	wg.Go(func() { _, complete, upErr = uploads(300, *conc/2, 500<<10) })
	meta, err = metadata(3000)
	wg.Wait()
	report("metadata during uploads", err)
	meta.print("GET/PUT")
	report("uploads during metadata", upErr)
	complete.print("POST to completed")

	accept, complete, err := uploads(20, 10, *large<<20)
	report(fmt.Sprintf("large uploads (%d MB, 10 at once)", *large), err)
	accept.print("POST to 202")
	complete.print("POST to completed")

	lists := &latencies{}
	err = parallel(50, 10, func(int) error {
		start := time.Now()
		defer lists.since(start)
		return expect("GET", "/albums", 200, nil)
	})
	report("list albums", err)
	lists.print("GET /albums")
}

func main() {
	flag.Parse()
	*base = strings.TrimRight(*base, "/")
	correctness()
	if *load {
		loadTests()
	}
	if failed {
		os.Exit(1)
	}
}
