package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// SignedURL is a link to one object for a short time; a PUT must send Headers as given.
type SignedURL struct {
	URL       string
	Headers   [][2]string
	ExpiresAt time.Time
}

// ObjectStore is the bucket driver-documents (TSD §5.8). Keys and URLs are never logged.
type ObjectStore interface {
	SignPut(ctx context.Context, key, contentType string, size int64, sha256 []byte, ttl time.Duration) (SignedURL, error)
	SignGet(ctx context.Context, key string, ttl time.Duration) (SignedURL, error)
	// Stat reads an object's size and SHA-256; false when it is not there.
	Stat(ctx context.Context, key string) (size int64, sha256 []byte, ok bool, err error)
	Delete(ctx context.Context, key string) error
}

const (
	photoType = "image/jpeg"
	linkTTL   = 5 * time.Minute
	// uploadMargin keeps the cleanup away from a photo that is being submitted just now.
	uploadMargin = time.Hour
)

// NewUpload is CreateUpload's input.
type NewUpload struct {
	DriverID, VehicleID, Page string
	Kind                      domain.DocKind
	Size                      int64
	SHA256                    []byte
}

// CreateUpload signs a PUT for one photo of a paper (DRV-BR-11).
func (s *Service) CreateUpload(ctx context.Context, n NewUpload) (string, SignedURL, error) {
	switch {
	case !n.Kind.Known() || !slices.Contains(n.Kind.Pages(), n.Page):
		return "", SignedURL{}, apperr.New(apperr.Invalid, "", "unknown document kind, or a page it does not have")
	case n.Size <= 0 || n.Size > domain.MaxPhotoBytes || len(n.SHA256) != 32:
		return "", SignedURL{}, apperr.New(apperr.Invalid, "", "a photo needs its size, at most 4 MiB, and its SHA-256")
	}
	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		return "", SignedURL{}, err
	}
	p := domain.Photo{ID: uuid.NewString(), DriverID: n.DriverID, Kind: n.Kind, Page: n.Page, ObjectKey: hex.EncodeToString(key[:]),
		Size: n.Size, SHA256: n.SHA256, CreatedAt: s.now()}
	err := s.Store.Tx(ctx, func(tx Tx) error {
		vehicleID, err := s.paperOf(ctx, tx, n.DriverID, n.VehicleID, n.Kind)
		if err != nil {
			return err
		}
		p.VehicleID = vehicleID
		return tx.InsertPhoto(ctx, p)
	})
	if err != nil {
		return "", SignedURL{}, err
	}
	u, err := s.Objects.SignPut(ctx, p.ObjectKey, photoType, p.Size, p.SHA256, linkTTL)
	return p.ID, u, err
}

// paperOf checks that the driver may send a paper of this kind now, and returns the car it
// belongs to ("" for the driver's own).
func (s *Service) paperOf(ctx context.Context, tx Tx, driverID, vehicleID string, k domain.DocKind) (string, error) {
	d, err := tx.Driver(ctx, driverID, true)
	if err != nil {
		return "", err
	}
	if d.Status == domain.Deactivated || d.Status == domain.Rejected || d.Status == domain.SignedUp {
		return "", illegal("complete the profile first, or the account is closed")
	}
	if !k.ForVehicle() {
		return "", nil
	}
	if vehicleID == "" {
		return "", apperr.New(apperr.Invalid, "", "vehicle_id is required for vehicle documents")
	}
	v, err := vehicleOf(ctx, tx, driverID, vehicleID)
	if err == nil && v.State == domain.VehicleInactive {
		err = apperr.New(apperr.NotFound, domain.ReasonVehicleNotFound, "vehicle not in use")
	}
	return vehicleID, err
}

func uploadMissing() error {
	return apperr.New(apperr.FailedPrecondition, domain.ReasonUploadNotFound, "a photo was not sent, is too old, or was used already")
}

// uploaded reads the uploads of a paper and checks them against the store: one per page of
// the kind, all this driver's and unused, each as large and with the content that was signed.
func (s *Service) uploaded(ctx context.Context, n NewDocument) error {
	var photos []domain.Photo
	if err := s.Store.Tx(ctx, func(tx Tx) (err error) {
		photos, err = tx.UnusedPhotos(ctx, n.DriverID, n.UploadIDs)
		return err
	}); err != nil {
		return err
	}
	if len(photos) != len(n.UploadIDs) {
		return uploadMissing()
	}
	vehicleID := ""
	if n.Kind.ForVehicle() {
		vehicleID = n.VehicleID
	}
	var pages []string
	oldest := s.now().Add(-s.params().UnusedPhotoMax)
	for _, p := range photos {
		if p.Kind != n.Kind || p.VehicleID != vehicleID || p.CreatedAt.Before(oldest) {
			return uploadMissing()
		}
		pages = append(pages, p.Page)
	}
	want := slices.Sorted(slices.Values(n.Kind.Pages()))
	if slices.Sort(pages); !slices.Equal(pages, want) {
		return apperr.New(apperr.FailedPrecondition, domain.ReasonPhotosIncomplete, "a paper needs one photo of each of its pages")
	}
	for _, p := range photos {
		size, sum, ok, err := s.Objects.Stat(ctx, p.ObjectKey)
		switch {
		case err != nil:
			return apperr.Wrap(apperr.Unavailable, "", err)
		case !ok:
			return uploadMissing()
		case size != p.Size || !bytes.Equal(sum, p.SHA256):
			return apperr.New(apperr.FailedPrecondition, domain.ReasonUploadMismatch, "a photo is not the one that was announced")
		}
	}
	return nil
}

// PhotoLink is one page of a paper for the reviewer.
type PhotoLink struct {
	Page string
	URL  SignedURL
}

// DocumentPhotos signs links to a paper's photos for a reviewer. ops-bff has recorded who
// looks before it calls this (OPS-BR-04).
func (s *Service) DocumentPhotos(ctx context.Context, documentID string) (driverID string, links []PhotoLink, err error) {
	var doc domain.Document
	var photos []domain.Photo
	if err := s.Store.Tx(ctx, func(tx Tx) (err error) {
		if doc, err = tx.Document(ctx, documentID); err != nil {
			return err
		}
		photos, err = tx.DocumentPhotos(ctx, documentID)
		return err
	}); err != nil {
		return "", nil, err
	}
	pages := doc.Kind.Pages()
	slices.SortFunc(photos, func(a, b domain.Photo) int { return slices.Index(pages, a.Page) - slices.Index(pages, b.Page) })
	for _, p := range photos {
		u, err := s.Objects.SignGet(ctx, p.ObjectKey, linkTTL)
		if err != nil {
			return "", nil, apperr.Wrap(apperr.Unavailable, "", err)
		}
		links = append(links, PhotoLink{Page: p.Page, URL: u})
	}
	return doc.DriverID, links, nil
}

// DeleteUnusedPhotos removes photos that no paper used within DRV-P-12 (DRV-BR-11).
func (s *Service) DeleteUnusedPhotos(ctx context.Context) (int, error) {
	n := 0
	for {
		photos, err := s.Store.UnusedPhotosBefore(ctx, s.now().Add(-s.params().UnusedPhotoMax-uploadMargin), 100)
		if err != nil || len(photos) == 0 {
			if n > 0 {
				slog.InfoContext(ctx, "unused photos deleted", "count", n)
			}
			return n, err
		}
		for _, p := range photos {
			if err := s.Objects.Delete(ctx, p.ObjectKey); err != nil {
				return n, err
			}
			if err := s.Store.DeletePhoto(ctx, p.ID); err != nil {
				return n, err
			}
			n++
		}
	}
}
