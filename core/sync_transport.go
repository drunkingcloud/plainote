package core

import (
	"context"
	"errors"
	"time"
)

var (
	ErrNotFound           = errors.New("remote resource not found")
	ErrPreconditionFailed = errors.New("remote resource modified concurrently (ETag mismatch)")
	ErrUnauthorized       = errors.New("authentication failed (check username or app password)")
	ErrRateLimited        = errors.New("remote rate limited (429)")
)

// TransportCaps advertises backend capabilities so the sync engine can degrade cleanly.
type TransportCaps struct {
	SupportsIfMatch bool
	MaxListItems    int // e.g. 750 for Nutstore; 0 means unlimited
}

// RemoteInfo holds metadata about a remote file or directory.
type RemoteInfo struct {
	Path    string
	Name    string
	IsDir   bool
	Size    int64
	ETag    string
	ModTime time.Time
}

// Transport is the pluggable storage backend interface (WebDAV first; S3/Git can implement this later).
type Transport interface {
	Capabilities() TransportCaps
	TestConnection(ctx context.Context) error
	Stat(ctx context.Context, relPath string) (*RemoteInfo, error)
	Get(ctx context.Context, relPath string) ([]byte, string, error)
	Put(ctx context.Context, relPath string, data []byte, ifMatchETag string) (string, error)
	Delete(ctx context.Context, relPath string) error
	MkdirAll(ctx context.Context, relDir string) error
	List(ctx context.Context, relDir string) ([]RemoteInfo, error)
}
