// Package pluginkit provides reusable primitives shared by Persona extensions.
package pluginkit

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"
)

// ErrDecompressedTooLarge is returned when a decompressed archive member or
// stream would exceed the caller-supplied byte limit. It wraps the underlying
// limit so callers can use errors.Is to distinguish an oversized archive from
// a corrupt one.
var ErrDecompressedTooLarge = errors.New("pluginkit: decompressed archive exceeds the size limit")

// errInvalidMaxBytes reports a limit that cannot be used safely with the
// maxBytes+1 look-ahead read. math.MaxInt64 is rejected because adding one
// wraps to a negative LimitReader n.
func invalidMaxBytesError(maxBytes int64) error {
	return fmt.Errorf("pluginkit: invalid maxBytes %d", maxBytes)
}

// validateMaxBytes fail-closes on limits that cannot be expressed with the
// internal maxBytes+1 guard.
func validateMaxBytes(maxBytes int64) error {
	if maxBytes < 0 {
		return invalidMaxBytesError(maxBytes)
	}
	if maxBytes == math.MaxInt64 {
		return invalidMaxBytesError(maxBytes)
	}
	return nil
}

// GunzipBounded decompresses gzip data from r and returns at most maxBytes
// decompressed bytes. It reads maxBytes+1 bytes through io.LimitReader so a
// high-compression bomb is truncated after one extra byte instead of being
// fully materialized, and returns an error wrapping ErrDecompressedTooLarge
// when the stream exceeds maxBytes. A successful read also checks the gzip
// reader's Close error so truncated streams and CRC failures are not missed.
func GunzipBounded(r io.Reader, maxBytes int64) ([]byte, error) {
	if r == nil {
		return nil, errors.New("pluginkit: nil gzip reader")
	}
	if err := validateMaxBytes(maxBytes); err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	return readBoundedWithClose(zr, zr.Close, maxBytes)
}

// GunzipBytesBounded decompresses an in-memory gzip payload src with the same
// fail-closed guarantees as GunzipBounded.
func GunzipBytesBounded(src []byte, maxBytes int64) ([]byte, error) {
	if err := validateMaxBytes(maxBytes); err != nil {
		return nil, err
	}
	return GunzipBounded(bytes.NewReader(src), maxBytes)
}

// ReadZipFileBounded opens zip member f and reads at most maxBytes
// decompressed bytes. It fail-closes on a nil member or an unusable limit,
// truncates after maxBytes+1 bytes, and checks the member reader's Close error
// to catch truncation and CRC damage.
func ReadZipFileBounded(f *zip.File, maxBytes int64) ([]byte, error) {
	if f == nil {
		return nil, errors.New("pluginkit: nil zip file")
	}
	if err := validateMaxBytes(maxBytes); err != nil {
		return nil, err
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	return readBoundedWithClose(rc, rc.Close, maxBytes)
}

// readBoundedWithClose performs the bounded maxBytes+1 read and always closes
// the reader. On a successful bounded read it surfaces the close error; when
// the read or size check already failed, that primary error is preserved.
func readBoundedWithClose(r io.Reader, close func() error, maxBytes int64) (data []byte, err error) {
	defer func() {
		if close == nil {
			return
		}
		if cerr := close(); cerr != nil && err == nil {
			err = cerr
		}
	}()

	data, readErr := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if readErr != nil {
		return nil, readErr
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: limit %d bytes", ErrDecompressedTooLarge, maxBytes)
	}
	return data, nil
}
