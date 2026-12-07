// Package albumstore implements the ChaosArena v1-album-store contract.
package albumstore

import (
	"context"
	"io"
	"time"
)

const (
	StatusProcessing = "processing"
	StatusCompleted  = "completed"
	StatusFailed     = "failed"
)

type Album struct {
	AlbumID     string `json:"album_id" dynamodbav:"album_id"`
	Title       string `json:"title" dynamodbav:"title"`
	Description string `json:"description" dynamodbav:"description"`
	Owner       string `json:"owner" dynamodbav:"owner"`
}

type Photo struct {
	PhotoID   string `dynamodbav:"photo_id"`
	AlbumID   string `dynamodbav:"album_id"`
	Seq       int64  `dynamodbav:"seq"`
	Status    string `dynamodbav:"status"`
	CreatedAt int64  `dynamodbav:"created_at"` // Unix seconds
}

// Store holds album and photo metadata. Reads must be strongly consistent.
type Store interface {
	PutAlbum(ctx context.Context, a Album) (created bool, err error)
	GetAlbum(ctx context.Context, id string) (a Album, found bool, err error)
	ListAlbums(ctx context.Context) ([]Album, error)

	// NextSeq atomically increments the album's photo counter; the first call returns 1.
	NextSeq(ctx context.Context, albumID string) (int64, error)
	PutPhoto(ctx context.Context, p Photo) error
	GetPhoto(ctx context.Context, albumID, photoID string) (p Photo, found bool, err error)
	// SetPhotoStatus never recreates a deleted photo; found is false if it is gone.
	SetPhotoStatus(ctx context.Context, photoID, status string) (found bool, err error)
	// DeletePhoto succeeds when the photo does not exist.
	DeletePhoto(ctx context.Context, albumID, photoID string) error
}

// Blobs holds the photo files.
type Blobs interface {
	// Upload stores body until EOF. If body returns an error, nothing is stored.
	Upload(ctx context.Context, key, contentType string, body io.Reader) error
	Delete(ctx context.Context, key string) error
	URL(ctx context.Context, key string, ttl time.Duration) (string, error)
}
