package albumstore

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	maxPhotoBytes = 200 << 20
	maxAlbumBytes = 1 << 20

	urlTTL        = time.Hour
	listTimeout   = 30 * time.Second
	deleteTimeout = 4500 * time.Millisecond // the contract allows 5s

	// finishTimeout bounds background work after the 202. A photo still
	// "processing" after staleAfter lost its task, so it is reported as failed.
	finishTimeout = 10 * time.Minute
	staleAfter    = 15 * time.Minute
)

var (
	errStorage = errors.New("photo storage failed")
	errAborted = errors.New("photo upload aborted")
)

type Server struct {
	store      Store
	blobs      Blobs
	list       coalescer
	background sync.WaitGroup
}

func NewServer(store Store, blobs Blobs) *Server {
	s := &Server{store: store, blobs: blobs}
	s.list.fn = func() ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), listTimeout)
		defer cancel()
		albums, err := store.ListAlbums(ctx)
		if err != nil {
			return nil, err
		}
		if albums == nil {
			albums = []Album{}
		}
		return json.Marshal(albums)
	}
	return s
}

// Wait blocks until every accepted photo has finished processing. Call it
// after the HTTP server has shut down.
func (s *Server) Wait() { s.background.Wait() }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /albums", s.listAlbums)
	mux.HandleFunc("PUT /albums/{album_id}", s.putAlbum)
	mux.HandleFunc("GET /albums/{album_id}", s.getAlbum)
	mux.HandleFunc("POST /albums/{album_id}/photos", s.uploadPhoto)
	mux.HandleFunc("GET /albums/{album_id}/photos/{photo_id}", s.getPhoto)
	mux.HandleFunc("DELETE /albums/{album_id}/photos/{photo_id}", s.deletePhoto)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	return mux
}

func (s *Server) putAlbum(w http.ResponseWriter, r *http.Request) {
	var a Album
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAlbumBytes)).Decode(&a); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	a.AlbumID = r.PathValue("album_id") // the path is authoritative

	created, err := s.store.PutAlbum(r.Context(), a)
	if err != nil {
		unavailable(w, "put album", err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, a)
}

func (s *Server) getAlbum(w http.ResponseWriter, r *http.Request) {
	a, found, err := s.store.GetAlbum(r.Context(), r.PathValue("album_id"))
	if err != nil {
		unavailable(w, "get album", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) listAlbums(w http.ResponseWriter, r *http.Request) {
	body, err := s.list.get(r.Context())
	if err != nil {
		unavailable(w, "list albums", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}

// uploadPhoto streams the file to blob storage while it is still arriving, so
// when the last byte is read most of the transfer is already done. It then
// assigns seq, records the photo and returns 202; a goroutine waits for the
// storage upload to finish and marks the photo completed.
func (s *Server) uploadPhoto(w http.ResponseWriter, r *http.Request) {
	part, err := photoPart(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing or malformed photo field")
		return
	}
	contentType := part.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	albumID, photoID := r.PathValue("album_id"), uuid.NewString()
	key := blobKey(albumID, photoID)

	// The upload outlives this request, so it must not use the request context.
	uploadCtx, cancelUpload := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	uploaded := make(chan error, 1)
	s.background.Go(func() {
		err := s.blobs.Upload(uploadCtx, key, contentType, pr)
		pr.CloseWithError(errStorage) // unblocks the copy below if storage failed early
		uploaded <- err
	})

	if err := receive(pw, part); err != nil {
		// Pass on errAborted, not err: a dropped connection surfaces as
		// io.ErrUnexpectedEOF, which a reader could mistake for the end of the
		// file and store a truncated photo.
		pw.CloseWithError(errAborted)
		<-uploaded
		cancelUpload()
		if errors.Is(err, errStorage) {
			unavailable(w, "upload photo", err)
		} else {
			writeError(w, http.StatusBadRequest, "missing or malformed photo field")
		}
		return
	}
	pw.Close()

	// seq is assigned only after a valid file arrived, so rejected uploads
	// leave no gaps in the sequence.
	photo := Photo{PhotoID: photoID, AlbumID: albumID, Status: StatusProcessing, CreatedAt: time.Now().Unix()}
	photo.Seq, err = s.store.NextSeq(r.Context(), albumID)
	if err == nil {
		err = s.store.PutPhoto(r.Context(), photo)
	}
	if err != nil {
		// PutPhoto may have been applied despite the error. finish() handles
		// both cases: it completes the record, or removes the orphaned file.
		log.Printf("record photo %s: %v", photoID, err)
	}
	s.background.Go(func() {
		defer cancelUpload()
		stop := time.AfterFunc(finishTimeout, cancelUpload)
		defer stop.Stop()
		s.finish(photo, <-uploaded)
	})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "temporarily unavailable")
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"photo_id": photo.PhotoID,
		"seq":      photo.Seq,
		"status":   photo.Status,
	})
}

// photoPart returns the "photo" part of a multipart request, unread.
func photoPart(r *http.Request) (*multipart.Part, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}
	for {
		part, err := mr.NextPart()
		if err != nil {
			return nil, err
		}
		if part.FormName() == "photo" {
			return part, nil
		}
	}
}

// receive copies the file into pw, rejecting empty and oversized files.
func receive(pw *io.PipeWriter, part io.Reader) error {
	// multipart hands out ~4 KB at a time; batch the writes so a 200 MB file
	// does not cost 50,000 goroutine switches.
	bw := bufio.NewWriterSize(pw, 256<<10)
	n, err := io.Copy(bw, io.LimitReader(part, maxPhotoBytes+1))
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("photo is empty")
	}
	if n > maxPhotoBytes {
		return errors.New("photo is too large")
	}
	return bw.Flush()
}

// finish records the result of the storage upload.
func (s *Server) finish(p Photo, uploadErr error) {
	status := StatusCompleted
	if uploadErr != nil {
		log.Printf("photo %s: upload failed: %v", p.PhotoID, uploadErr)
		status = StatusFailed
	}

	var found bool
	err := retry(func(ctx context.Context) (err error) {
		found, err = s.store.SetPhotoStatus(ctx, p.PhotoID, status)
		return err
	})
	if err != nil {
		log.Printf("photo %s: set status %s: %v", p.PhotoID, status, err)
		return
	}
	if found {
		return
	}
	// The photo was deleted while its file was still uploading. That delete
	// may have run before the file existed, so remove the file here.
	if err := retry(func(ctx context.Context) error {
		return s.blobs.Delete(ctx, blobKey(p.AlbumID, p.PhotoID))
	}); err != nil {
		log.Printf("photo %s: remove file after delete: %v", p.PhotoID, err)
	}
}

func retry(op func(context.Context) error) error {
	var err error
	for attempt := range 5 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 200 * time.Millisecond)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err = op(ctx)
		cancel()
		if err == nil {
			return nil
		}
	}
	return err
}

func (s *Server) getPhoto(w http.ResponseWriter, r *http.Request) {
	p, found, err := s.store.GetPhoto(r.Context(), r.PathValue("album_id"), r.PathValue("photo_id"))
	if err != nil {
		unavailable(w, "get photo", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if p.Status == StatusProcessing && time.Since(time.Unix(p.CreatedAt, 0)) > staleAfter {
		p.Status = StatusFailed
	}

	resp := struct {
		PhotoID string `json:"photo_id"`
		AlbumID string `json:"album_id"`
		Seq     int64  `json:"seq"`
		Status  string `json:"status"`
		URL     string `json:"url,omitempty"`
	}{p.PhotoID, p.AlbumID, p.Seq, p.Status, ""}
	if p.Status == StatusCompleted {
		if resp.URL, err = s.blobs.URL(r.Context(), blobKey(p.AlbumID, p.PhotoID), urlTTL); err != nil {
			unavailable(w, "photo url", err)
			return
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// deletePhoto removes the metadata before the file. In that order an upload
// still in flight always notices the delete (see finish). The file delete runs
// even when the metadata is already gone, so retrying a half-failed delete works.
func (s *Server) deletePhoto(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), deleteTimeout)
	defer cancel()

	albumID, photoID := r.PathValue("album_id"), r.PathValue("photo_id")
	if err := s.store.DeletePhoto(ctx, albumID, photoID); err != nil {
		unavailable(w, "delete photo metadata", err)
		return
	}
	if err := s.blobs.Delete(ctx, blobKey(albumID, photoID)); err != nil {
		unavailable(w, "delete photo file", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func blobKey(albumID, photoID string) string {
	return "albums/" + albumID + "/photos/" + photoID
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func unavailable(w http.ResponseWriter, op string, err error) {
	log.Printf("%s: %v", op, err)
	writeError(w, http.StatusServiceUnavailable, "temporarily unavailable")
}
