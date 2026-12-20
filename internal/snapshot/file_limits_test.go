package snapshot

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerationReadBounds(t *testing.T) {
	dir, raw := writeRaw(t, fileGeneration())
	t.Run("untrusted length", func(t *testing.T) {
		data := append(bytes.Clone(raw), make([]byte, 1<<20)...)
		binary.LittleEndian.PutUint64(data[headerSize-8:], math.MaxUint64)
		r := bytes.NewReader(data)
		if _, err := ReadGeneration(r); err == nil {
			t.Error("accepted oversized declaration")
		}
		if n := len(data) - r.Len(); n != headerSize {
			t.Errorf("read %d bytes, want just the header", n)
		}
	})
	t.Run("small declaration with trailing data", func(t *testing.T) {
		data := append(bytes.Clone(raw), make([]byte, 1<<20)...)
		r := bytes.NewReader(data)
		if _, err := ReadGeneration(r); !errors.Is(err, ErrTrailingBytes) {
			t.Errorf("trailing data: %v", err)
		}
		if n := len(data) - r.Len(); n != len(raw)+1 {
			t.Errorf("read %d bytes, want %d with one probe", n, len(raw)+1)
		}
	})
	t.Run("oversized file", func(t *testing.T) {
		path := GenerationPath(dir)
		if err := os.Truncate(path, (64<<20)+1); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := ReadGeneration(f); err == nil {
			t.Fatal("accepted oversized file")
		}
		if pos, err := f.Seek(0, io.SeekCurrent); err != nil || pos != 0 {
			t.Fatalf("read %d bytes of oversized file, %v", pos, err)
		}
	})
}

func TestPublishedCounterBounds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, publishedFileName)
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const largest = "18446744073709551615\n"
	write(largest)
	if n, err := LastPublished(dir); err != nil || n != math.MaxUint64 {
		t.Errorf("at limit: %d, %v", n, err)
	}
	write(largest + " ")
	if n, err := LastPublished(dir); err == nil {
		t.Errorf("accepted oversized counter %d", n)
	}
}

func TestGenerationPublicationBounds(t *testing.T) {
	// Vary only the error string so the real writer produces an exact-size file.
	const limit = 64 << 20
	_, raw := writeRaw(t, Generation{Number: 1, Err: errors.New("")})
	room := limit - len(raw) + 1 // includes the length prefix
	var prefix [binary.MaxVarintLen64]byte
	size := room - binary.PutUvarint(prefix[:], uint64(room))
	msg := strings.Repeat("x", size+1)
	dir := t.TempDir()
	if err := PublishGeneration(dir, Generation{Number: 1, Err: errors.New(msg[:size])}); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(GenerationPath(dir))
	if err != nil || before.Size() != limit {
		t.Fatalf("at limit: %v, %v", before, err)
	}
	if g, err := LoadGeneration(dir); err != nil || g.Number != 1 || g.Err == nil || g.Err.Error() != msg[:size] {
		t.Fatalf("load at limit: generation %d, %v", g.Number, err)
	}
	if err := PublishGeneration(dir, Generation{Number: 2, Err: errors.New(msg)}); err == nil {
		t.Error("published an oversized generation")
	}
	if after, err := os.Stat(GenerationPath(dir)); err != nil || !os.SameFile(before, after) {
		t.Errorf("replaced previous file: %v, %v", after, err)
	}
	if n, err := LastPublished(dir); err != nil || n != 1 {
		t.Errorf("counter advanced to %d, %v", n, err)
	}
	if err := PublishGeneration(dir, Generation{Number: 2}); err != nil {
		t.Errorf("valid retry: %v", err)
	}
}

func TestGenerationRefusesOversizedDecodedSlice(t *testing.T) {
	_, raw := writeRaw(t, Generation{Number: 1})
	// Listed is last. The count fits the remaining encoded bytes, but
	// allocating that many PrefilterMeasurements exceeds the decoded limit.
	const count = 2 << 20
	raw = binary.AppendUvarint(raw[:len(raw)-checksumSize-1], count+1)
	raw = append(raw, bytes.Repeat([]byte{0xff}, count)...)
	payload := raw[headerSize:]
	binary.LittleEndian.PutUint64(raw[headerSize-8:], uint64(len(payload)))
	raw = binary.LittleEndian.AppendUint32(raw, crc32.Checksum(payload, castagnoli))
	if _, err := ReadGeneration(bytes.NewReader(raw)); !errors.Is(err, ErrGenerationTooLarge) {
		t.Fatalf("want size refusal before decoding the first element, got %v", err)
	}
}
