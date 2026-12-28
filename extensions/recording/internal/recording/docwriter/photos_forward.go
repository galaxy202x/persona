package docwriter

import (
	"context"
	"strconv"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// PhotosForRoom returns the photos queued for the room (oldest first) and the
// pending withdrawals.
func (s *Service) PhotosForRoom(ctx context.Context, id string) (queued []materialalgo.Photo, withdraw []materialalgo.PhotoRef, err error) {
	did, err := domainID(id)
	if err != nil {
		return nil, nil, ErrNotFound
	}
	book, err := s.readPhotoBook(ctx, did)
	if err != nil {
		return nil, nil, err
	}
	queued, withdraw = materialalgo.RoomPhotos(book)
	return queued, withdraw, nil
}

func (s *Service) readPhotoBook(ctx context.Context, did kbdoc.DomainID) (materialalgo.PhotoBook, error) {
	cur, err := s.store.ReadBook(ctx, did, kbdoc.BookPhotos)
	if err != nil && !isNotFound(err) {
		return materialalgo.PhotoBook{}, err
	}
	b := materialalgo.PhotoBook{Photos: []materialalgo.StoredPhoto{}}
	if err := decodeBook(cur.Data, &b); err != nil {
		return materialalgo.PhotoBook{}, err
	}
	if b.Photos == nil {
		b.Photos = []materialalgo.StoredPhoto{}
	}
	normalizePhotoNext(&b)
	return b, nil
}

func (s *Service) updatePhotoBookApply(ctx context.Context, id string, apply func(*materialalgo.PhotoBook) (bool, bool, error)) (int64, error) {
	did, err := domainID(id)
	if err != nil {
		return 0, ErrNotFound
	}
	if _, _, exists, err := s.loadMeta(ctx, did); err != nil {
		return 0, err
	} else if !exists {
		return 0, ErrNotFound
	}
	bump := false
	_, rev, err := s.updateBookWithRetry(ctx, did, kbdoc.BookPhotos, func(cur kbdoc.BookPatch) ([]byte, bool, error) {
		b := materialalgo.PhotoBook{Photos: []materialalgo.StoredPhoto{}}
		if err := decodeBook(cur.Data, &b); err != nil {
			return nil, false, err
		}
		if b.Photos == nil {
			b.Photos = []materialalgo.StoredPhoto{}
		}
		normalizePhotoNext(&b)
		write, bumpRev, err := apply(&b)
		if err != nil {
			return nil, false, err
		}
		if !write {
			return nil, true, nil
		}
		if bumpRev {
			b.Rev = cur.Revision + 1
			bump = true
		}
		raw, err := encodeBook(&b)
		if err != nil {
			return nil, false, err
		}
		return raw, false, nil
	})
	_ = bump
	return rev, err
}

// PhotoSending marks photo n as forwarded before sending it into the room.
func (s *Service) PhotoSending(ctx context.Context, id string, n int) error {
	_, err := s.updatePhotoBookApply(ctx, id, func(b *materialalgo.PhotoBook) (bool, bool, error) {
		return materialalgo.ApplySending(b, n)
	})
	return err
}

// PhotoForwarded marks photo n as delivered into the room (no longer queued).
func (s *Service) PhotoForwarded(ctx context.Context, id string, n int) error {
	_, err := s.updatePhotoBookApply(ctx, id, func(b *materialalgo.PhotoBook) (bool, bool, error) {
		return materialalgo.ApplyForwarded(b, n)
	})
	return err
}

// PhotoWithdrawn marks a pending withdrawal as told to the room.
func (s *Service) PhotoWithdrawn(ctx context.Context, id string, n int) error {
	_, err := s.updatePhotoBookApply(ctx, id, func(b *materialalgo.PhotoBook) (bool, bool, error) {
		return materialalgo.ApplyWithdrawn(b, n)
	})
	return err
}

// PhotoNote stores the room's note on a forwarded photo.
func (s *Service) PhotoNote(ctx context.Context, id string, n int, text string) error {
	clean, err := materialalgo.CleanNote(text)
	if err != nil {
		return validationError(materialalgo.ErrBadPhoto, "%s", err.Error())
	}
	_, err = s.updatePhotoBookApply(ctx, id, func(b *materialalgo.PhotoBook) (bool, bool, error) {
		return materialalgo.ApplyNote(b, n, clean)
	})
	return err
}

// legacyPhotoAssetID is the Core-reserved logical asset id for pre-cutover
// meeting photos stored under attachments/p<n>.*.
func legacyPhotoAssetID(n int) kbdoc.AssetID {
	return kbdoc.AssetID("photo-" + strconv.Itoa(n))
}

// PhotoImage returns the stored image bytes and MIME type of photo n.
func (s *Service) PhotoImage(ctx context.Context, id string, n int) (string, []byte, error) {
	did, err := domainID(id)
	if err != nil {
		return "", nil, ErrNotFound
	}
	book, err := s.readPhotoBook(ctx, did)
	if err != nil {
		return "", nil, err
	}
	for _, p := range book.Photos {
		if p.N != n {
			continue
		}
		var (
			chunk kbdoc.AssetChunk
			err   error
		)
		if p.ID != "" {
			chunk, err = s.store.GetAsset(ctx, did, photoAssetID(p.ID), 0, maxPhotoAssetRead)
		}
		if (p.ID == "" || isNotFound(err)) && p.N > 0 {
			chunk, err = s.store.GetAsset(ctx, did, legacyPhotoAssetID(p.N), 0, maxPhotoAssetRead)
		} else if p.ID == "" {
			return "", nil, ErrPhotoNotFound
		}
		if err != nil {
			if isNotFound(err) {
				return "", nil, ErrPhotoNotFound
			}
			return "", nil, err
		}
		mime := string(p.Mime)
		if mime == "" {
			mime = chunk.Ref.MIME
		}
		return mime, chunk.Data, nil
	}
	if materialalgo.RefIndex(book.Deleted, n) >= 0 {
		return "", nil, ErrPhotoNotFound
	}
	return "", nil, ErrPhotoNotFound
}

const maxPhotoAssetRead = 2 << 20

// MeetingPhotos returns the listed photos of recording id in book order
// (oldest first), each with its caption, recognized text and room note.
func (s *Service) MeetingPhotos(ctx context.Context, id string) ([]materialalgo.Photo, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, ErrNotFound
	}
	book, err := s.readPhotoBook(ctx, did)
	if err != nil {
		return nil, err
	}
	out := make([]materialalgo.Photo, 0, len(book.Photos))
	for _, p := range book.Photos {
		out = append(out, materialalgo.PhotoOf(p, nil))
	}
	return out, nil
}
