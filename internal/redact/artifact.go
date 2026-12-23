package redact

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"unicode/utf16"
	"unicode/utf8"
)

// Artifact returns sanitized file contents. Binary data is preserved if it
// has no detected credential, otherwise the artifact must not be published.
func Artifact(data []byte) ([]byte, error) {
	if bytes.HasPrefix(data, []byte{0xff, 0xfe}) {
		return redactUTF16(data, binary.LittleEndian)
	}
	if bytes.HasPrefix(data, []byte{0xfe, 0xff}) {
		return redactUTF16(data, binary.BigEndian)
	}
	safe := Bytes(data)
	if bytes.Equal(safe, data) {
		budget := int64(maxArchiveBytes)
		if err := inspectArchive(data, 0, &budget); err != nil {
			return nil, err
		}
		return data, nil
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, ErrUnsafeArtifact
	}
	return safe, nil
}

func redactUTF16(data []byte, order binary.ByteOrder) ([]byte, error) {
	if len(data)%2 != 0 {
		return nil, ErrUnsafeArtifact
	}
	units := make([]uint16, (len(data)-2)/2)
	for i := range units {
		units[i] = order.Uint16(data[2+i*2:])
	}
	text := string(utf16.Decode(units))
	safe := Content(text)
	if safe == text {
		return data, nil
	}
	return append(append([]byte{}, data[:2]...), encodeUTF16(safe, order)...), nil
}

func encodeUTF16(text string, order binary.ByteOrder) []byte {
	units := utf16.Encode([]rune(text))
	data := make([]byte, len(units)*2)
	for i, u := range units {
		order.PutUint16(data[i*2:], u)
	}
	return data
}

// File sanitizes a regular file without following a symbolic link.
func File(path string) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck
	name := filepath.Base(path)
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("refusing non-regular artifact")
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return err
	}
	safe, err := Artifact(data)
	if err != nil {
		return err
	}
	if bytes.Equal(data, safe) {
		return nil
	}
	// Replace rather than truncate: an artifact may be hard-linked to a file
	// outside the evaluation output directory.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".redacted-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(safe); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return root.Rename(filepath.Base(tmp.Name()), name)
}

// Tree sanitizes an upload directory (or individual file). Missing roots are
// allowed because a failed evaluation may not have produced any artifacts.
// Any unsanitizable entry blocks publication of the entire tree.
func Tree(path string) error {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	}
	return filepath.WalkDir(path, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return Error(err)
		}
		if Text(name) != name {
			return errors.New("artifact name contains a credential")
		}
		if entry.IsDir() {
			return nil
		}
		return Error(File(name))
	})
}
