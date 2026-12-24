package redact

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
)

const (
	maxArchiveBytes = 128 << 20
	maxArchiveDepth = 4
)

// inspectArchive checks compressed artifacts without modifying their format.
// Deny encrypted, malformed, excessively nested or oversized archives because
// their contents cannot be safely inspected before publication.
func inspectArchive(data []byte, depth int, budget *int64) error {
	if depth > maxArchiveDepth {
		return ErrUnsafeArtifact
	}
	switch {
	case bytes.HasPrefix(data, []byte("PK\x03\x04")), bytes.HasPrefix(data, []byte("PK\x05\x06")):
		return inspectZIP(data, depth, budget)
	case bytes.HasPrefix(data, []byte{0x1f, 0x8b}):
		reader, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return ErrUnsafeArtifact
		}
		defer reader.Close() //nolint:errcheck
		return inspectMember(reader, depth, budget)
	case len(data) > 262 && string(data[257:262]) == "ustar":
		return inspectTAR(data, depth, budget)
	case bytes.HasPrefix(data, []byte("7z\xbc\xaf\x27\x1c")), bytes.HasPrefix(data, []byte("Rar!\x1a\x07")):
		return ErrUnsafeArtifact
	default:
		return nil
	}
}

func inspectZIP(data []byte, depth int, budget *int64) error {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ErrUnsafeArtifact
	}
	for _, entry := range archive.File {
		if Text(entry.Name) != entry.Name || Text(entry.Comment) != entry.Comment {
			return ErrUnsafeArtifact
		}
		if entry.FileInfo().IsDir() {
			continue
		}
		reader, err := entry.Open()
		if err != nil {
			return ErrUnsafeArtifact
		}
		inspectErr := inspectMember(reader, depth, budget)
		closeErr := reader.Close()
		if errors.Join(inspectErr, closeErr) != nil {
			return ErrUnsafeArtifact
		}
	}
	return nil
}

func inspectTAR(data []byte, depth int, budget *int64) error {
	reader := tar.NewReader(bytes.NewReader(data))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil || Text(header.Name) != header.Name || Text(header.Linkname) != header.Linkname {
			return ErrUnsafeArtifact
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		if err := inspectMember(reader, depth, budget); err != nil {
			return err
		}
	}
}

func inspectMember(reader io.Reader, depth int, budget *int64) error {
	data, err := io.ReadAll(io.LimitReader(reader, *budget+1))
	if err != nil || int64(len(data)) > *budget {
		return ErrUnsafeArtifact
	}
	*budget -= int64(len(data))
	if !bytes.Equal(Bytes(data), data) {
		return ErrUnsafeArtifact
	}
	return inspectArchive(data, depth+1, budget)
}
