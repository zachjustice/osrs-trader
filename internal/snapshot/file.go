package snapshot

// file.go writes and reads one Generation as one file, the whole interface
// between the scorer and flip web (ADR 0021).
//
// The file is a fixed header, a payload and a checksum:
//
//	magic       8 bytes  "flipgen\x00"
//	revision    uint32   formatRevision
//	layout      32 bytes SHA-256 of the payload's type layout
//	length      uint64   payload bytes
//	payload     wireGeneration, in the encoding below
//	checksum    uint32   CRC-32C of the payload
//
// The revision and the layout digest together are the format version. The
// payload is encoded by walking its Go types, so a field added to, removed
// from or retyped in Evaluation, Quote or PrefilterMeasurement changes the
// layout digest without anyone remembering to bump a number, and a reader
// built from other types refuses the file instead of misreading it. The
// revision covers changes to the encoding itself. Integers are varints,
// floats their exact IEEE-754 bits (NaN and infinities included), and every
// pointer and slice records whether it is nil, because several of them mean
// "unknown" rather than zero.
//
// A field tagged `snapshot:"-"` is research-only state that no Snapshot
// carries: production scores the control, which leaves it zero. It is
// neither described nor written, so adding one leaves the layout digest and
// every published file unchanged, and it decodes as its zero value.
//
// A reader refuses an unknown version, a file shorter than its header says,
// bytes after the checksum, and a payload that fails its checksum or does
// not decode to exactly its stated length. Nothing about a refused file is
// installed.

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

const (
	// generationFileName holds the current generation, and
	// publishedFileName the highest generation number ever published into
	// the directory, so a restarted scorer never reuses one even when the
	// current generation is unreadable.
	generationFileName = "current"
	publishedFileName  = "published"

	// formatRevision changes with the encoding itself; the layout digest
	// covers changes to the types it encodes.
	formatRevision uint32 = 1
)

var fileMagic = [8]byte{'f', 'l', 'i', 'p', 'g', 'e', 'n', 0}

const headerSize = len(fileMagic) + 4 + sha256.Size + 8

const (
	checksumSize       = 4
	maxGenerationBytes = 64 << 20
	maxDecodedBytes    = 128 << 20
	maxPayloadBytes    = maxGenerationBytes - headerSize - checksumSize
	maxPublishedBytes  = 21 // uint64 in decimal plus newline
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// Reasons LoadGeneration refuses a file.
var (
	ErrGenerationTooLarge = errors.New("generation exceeds size limit")
	ErrUnknownFormat      = errors.New("generation file has an unknown format version")
	ErrTruncated          = errors.New("generation file is truncated")
	ErrTrailingBytes      = errors.New("generation file has trailing bytes")
	ErrCorrupt            = errors.New("generation file is corrupt")
)

// wireGeneration is a Generation as the file holds it.
type wireGeneration struct {
	Number        uint64
	StartedAtMs   int64
	CompletedAtMs int64
	// Err is a failed cycle's cause, as text.
	Err *string
	// Snapshots keeps nil entries, so a partial cycle stays partial.
	Snapshots []*wireSnapshot
	Listed    []evaluate.PrefilterMeasurement
}

type wireSnapshot struct {
	Tier               int64
	GeneratedAtMs      int64
	LatestObservedAtMs int64
	// MeasurementsOf is the index of an earlier entry in Snapshots whose
	// measurements these are, or -1 when Measurements holds them. Every
	// tier a cycle scores retains the same admitted measurements, about a
	// thousand items' hours each, so they are written once.
	MeasurementsOf int64
	Measurements   []evaluate.PrefilterMeasurement
	Evaluations    []evaluate.Evaluation
}

// PublishGeneration records g.Number as the highest generation published
// into dir and then replaces dir's current generation with g, creating dir
// if needed. It refuses a g that is not newer than the highest number
// already published there, or when that number cannot be read.
//
// Each file is written to a temporary file in dir, synced, and renamed over
// its name, so a reader sees the previous generation or g, never part of
// one. The number is written first: a crash between the two writes leaves
// the number ahead of the generation, never behind it.
func PublishGeneration(dir string, g Generation) error {
	last, err := LastPublished(dir)
	if err != nil {
		return err
	}
	if g.Number <= last {
		return fmt.Errorf("generation %d is not newer than generation %d, already published in %s", g.Number, last, dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := encodeGeneration(g)
	if err != nil {
		return err
	}
	if err := replaceFile(dir, publishedFileName, func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "%d\n", g.Number)
		return err
	}); err != nil {
		return fmt.Errorf("record published generation %d: %w", g.Number, err)
	}
	if err := replaceFile(dir, generationFileName, func(w io.Writer) error { _, err := w.Write(raw); return err }); err != nil {
		return fmt.Errorf("write generation %d: %w", g.Number, err)
	}
	return nil
}

// LastPublished is the highest generation number published into dir, zero
// when none has been. A number that cannot be read is an error, not zero,
// because guessing low would reuse one.
func LastPublished(dir string) (uint64, error) {
	f, err := os.Open(filepath.Join(dir, publishedFileName))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxPublishedBytes+1))
	if err != nil {
		return 0, err
	}
	if len(raw) > maxPublishedBytes {
		return 0, fmt.Errorf("published generation number exceeds %d bytes", maxPublishedBytes)
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("read the published generation number in %s: %w", dir, err)
	}
	return n, nil
}

// LoadGeneration reads dir's current generation. A missing file is an
// error satisfying errors.Is(err, os.ErrNotExist); an unreadable one wraps
// ErrGenerationTooLarge, ErrUnknownFormat, ErrTruncated, ErrTrailingBytes
// or ErrCorrupt.
//
// The returned Generation's Snapshots and Listed are freshly decoded and
// owned by the caller; tiers that shared their measurements in the cycle
// share one decoded copy, which is safe because a Snapshot never writes
// them.
func LoadGeneration(dir string) (Generation, error) {
	f, err := os.Open(GenerationPath(dir))
	if err != nil {
		return Generation{}, err
	}
	defer f.Close()
	return ReadGeneration(f)
}

// GenerationPath is the file in dir that holds the current generation. A
// publication replaces it with a new file rather than rewriting it, so a
// reader that opened it keeps reading the generation it opened.
func GenerationPath(dir string) string { return filepath.Join(dir, generationFileName) }

// ReadGeneration reads one whole generation file from r, refusing what
// LoadGeneration refuses. A reader that opens GenerationPath itself can
// judge, from the file it holds, whether it has read that generation
// before.
func ReadGeneration(r io.Reader) (Generation, error) {
	var size int64 = -1
	if file, ok := r.(*os.File); ok {
		info, err := file.Stat()
		if err != nil {
			return Generation{}, err
		}
		size = info.Size()
		if size > maxGenerationBytes {
			return Generation{}, ErrGenerationTooLarge
		}
	}
	return decodeGeneration(r, size)
}

// replaceFile atomically replaces dir/name with what write produces. The
// temporary file is created with mode 0644 so the process umask, which the
// service unit sets, decides who else may read a generation.
func replaceFile(dir, name string, write func(io.Writer) error) (err error) {
	var f *os.File
	for attempt := 0; ; attempt++ {
		tmp := filepath.Join(dir, fmt.Sprintf(".%s.%016x.tmp", name, rand.Uint64()))
		f, err = os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil || !errors.Is(err, os.ErrExist) || attempt == 9 {
			break
		}
	}
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	bw := bufio.NewWriterSize(f, 1<<20)
	if err = write(bw); err != nil {
		return err
	}
	if err = bw.Flush(); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	// The rename is durable only once the directory entry is.
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func encodeGeneration(g Generation) ([]byte, error) {
	e := &encoder{b: make([]byte, headerSize)}
	if !e.budget.reserve(len(g.Snapshots), reflect.TypeFor[*Snapshot]().Size()) {
		return nil, ErrGenerationTooLarge
	}
	wg := wireGeneration{Number: g.Number, StartedAtMs: g.StartedAtMs, CompletedAtMs: g.CompletedAtMs, Listed: g.Listed}
	if g.Err != nil {
		msg := g.Err.Error()
		wg.Err = &msg
	}
	if g.Snapshots != nil {
		wg.Snapshots = make([]*wireSnapshot, len(g.Snapshots))
	}
	for i, s := range g.Snapshots {
		if s == nil {
			continue
		}
		if !e.budget.snapshot(len(s.measurements), len(s.evaluations)) {
			return nil, ErrGenerationTooLarge
		}
		ws := &wireSnapshot{
			Tier: int64(s.tier), GeneratedAtMs: s.generatedAtMs, LatestObservedAtMs: s.latestObservedAtMs,
			MeasurementsOf: -1, Evaluations: s.evaluations,
		}
		for j, earlier := range wg.Snapshots[:i] {
			if earlier != nil && earlier.MeasurementsOf < 0 && reflect.DeepEqual(earlier.Measurements, s.measurements) {
				ws.MeasurementsOf = int64(j)
				break
			}
		}
		if ws.MeasurementsOf < 0 {
			ws.Measurements = s.measurements
		}
		wg.Snapshots[i] = ws
	}

	c := wireCodec()
	c.enc(e, reflect.ValueOf(&wg).Elem())
	if e.tooLarge() {
		return nil, ErrGenerationTooLarge
	}

	header, payload := e.b[:headerSize], e.b[headerSize:]
	n := copy(header, fileMagic[:])
	binary.LittleEndian.PutUint32(header[n:], formatRevision)
	n += 4
	n += copy(header[n:], c.layout[:])
	binary.LittleEndian.PutUint64(header[n:], uint64(len(payload)))
	return binary.LittleEndian.AppendUint32(e.b, crc32.Checksum(payload, castagnoli)), nil
}

func decodeGeneration(r io.Reader, size int64) (Generation, error) {
	c := wireCodec()
	var header [headerSize]byte
	read, err := io.ReadFull(r, header[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return Generation{}, err
	}
	raw := header[:read]
	if len(raw) < len(fileMagic) {
		return Generation{}, fmt.Errorf("%w: %d bytes", ErrTruncated, len(raw))
	}
	if !bytes.Equal(raw[:len(fileMagic)], fileMagic[:]) {
		return Generation{}, fmt.Errorf("%w: not a generation file", ErrUnknownFormat)
	}
	if len(raw) < headerSize {
		return Generation{}, fmt.Errorf("%w: %d-byte header of %d", ErrTruncated, len(raw), headerSize)
	}
	n := len(fileMagic)
	revision := binary.LittleEndian.Uint32(raw[n:])
	n += 4
	layout := raw[n : n+sha256.Size]
	n += sha256.Size
	if revision != formatRevision || !bytes.Equal(layout, c.layout[:]) {
		return Generation{}, fmt.Errorf("%w: revision %d layout %x; this flip reads revision %d layout %x",
			ErrUnknownFormat, revision, layout[:8], formatRevision, c.layout[:8])
	}
	length := binary.LittleEndian.Uint64(raw[n:])
	if length > uint64(maxPayloadBytes) {
		return Generation{}, ErrGenerationTooLarge
	}
	want := int(length) + checksumSize
	if size >= 0 && size < int64(headerSize+want) {
		return Generation{}, ErrTruncated
	}
	// One extra byte detects trailing data even if the file grew after Stat.
	body := make([]byte, want+1)
	read, err = io.ReadFull(r, body)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return Generation{}, err
	}
	if read < want {
		return Generation{}, fmt.Errorf("%w: %d bytes after the header, want %d", ErrTruncated, read, want)
	}
	if read > want {
		return Generation{}, ErrTrailingBytes
	}
	payload := body[:length]
	if crc32.Checksum(payload, castagnoli) != binary.LittleEndian.Uint32(body[length:]) {
		return Generation{}, fmt.Errorf("%w: checksum mismatch", ErrCorrupt)
	}

	var wg wireGeneration
	d := &decoder{b: payload}
	if err := c.dec(d, reflect.ValueOf(&wg).Elem()); err != nil {
		return Generation{}, err
	}
	if d.off != len(d.b) {
		return Generation{}, fmt.Errorf("%w: payload decoded %d of %d bytes", ErrCorrupt, d.off, len(d.b))
	}

	g := Generation{Number: wg.Number, StartedAtMs: wg.StartedAtMs, CompletedAtMs: wg.CompletedAtMs, Listed: wg.Listed}
	if wg.Err != nil {
		g.Err = errors.New(*wg.Err)
	}
	if wg.Snapshots != nil {
		if !d.budget.reserve(len(wg.Snapshots), reflect.TypeFor[*Snapshot]().Size()) {
			return Generation{}, ErrGenerationTooLarge
		}
		g.Snapshots = make([]*Snapshot, len(wg.Snapshots))
	}
	for i, ws := range wg.Snapshots {
		if ws == nil {
			continue
		}
		measurements := ws.Measurements
		if ws.MeasurementsOf >= 0 {
			j := ws.MeasurementsOf
			if j >= int64(i) || wg.Snapshots[j] == nil || wg.Snapshots[j].MeasurementsOf >= 0 || ws.Measurements != nil {
				return Generation{}, fmt.Errorf("%w: tier %d shares measurements with entry %d", ErrCorrupt, ws.Tier, j)
			}
			measurements = wg.Snapshots[j].Measurements
		}
		if ws.Tier < math.MinInt32 || ws.Tier > math.MaxInt32 {
			return Generation{}, fmt.Errorf("%w: tier %d", ErrCorrupt, ws.Tier)
		}
		if !d.budget.snapshot(len(measurements), len(ws.Evaluations)) {
			return Generation{}, ErrGenerationTooLarge
		}
		s := own(int(ws.Tier), ws.GeneratedAtMs, measurements, ws.Evaluations)
		s.latestObservedAtMs = ws.LatestObservedAtMs
		g.Snapshots[i] = s
	}
	return g, nil
}

// -- the encoding ------------------------------------------------------------

// typeCodec encodes and decodes one Go type. layout is the SHA-256 of the
// type's description, which names every field and kind it reaches.
type typeCodec struct {
	enc    func(*encoder, reflect.Value)
	dec    func(*decoder, reflect.Value) error
	layout [sha256.Size]byte
}

// wireCodec is built once: describing and compiling the types by
// reflection is the slow part, and it never changes within a binary.
var wireCodec = sync.OnceValue(func() *typeCodec {
	t := reflect.TypeFor[wireGeneration]()
	var desc strings.Builder
	describe(&desc, t, 0)
	c := compile(t)
	c.layout = sha256.Sum256([]byte(desc.String()))
	return c
})

// describe writes t's layout: every field's name and kind, recursively.
// Type names are left out, since renaming a type changes nothing written.
func describe(b *strings.Builder, t reflect.Type, depth int) {
	if depth > 16 {
		panic("snapshot: generation layout nests too deeply (a recursive type?)")
	}
	switch t.Kind() {
	case reflect.Struct:
		b.WriteString("{")
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if notCarried(f) {
				continue
			}
			b.WriteString(f.Name + ":")
			describe(b, f.Type, depth+1)
			b.WriteString(";")
		}
		b.WriteString("}")
	case reflect.Pointer:
		b.WriteString("*")
		describe(b, t.Elem(), depth+1)
	case reflect.Slice:
		b.WriteString("[]")
		describe(b, t.Elem(), depth+1)
	default:
		b.WriteString(t.Kind().String())
	}
}

// compile builds t's codec. Every value it encodes takes at least one
// byte, which is what lets the decoder bound a slice's length by the bytes
// left. It panics on a kind the format does not carry, or an unexported
// field the decoder could not set, so such a change fails every test in
// this package rather than writing a file that loses data.
func compile(t reflect.Type) *typeCodec {
	switch t.Kind() {
	case reflect.Bool:
		return &typeCodec{
			enc: func(e *encoder, v reflect.Value) {
				if v.Bool() {
					e.b = append(e.b, 1)
				} else {
					e.b = append(e.b, 0)
				}
			},
			dec: func(d *decoder, v reflect.Value) error {
				b, err := d.byte()
				if err != nil || b > 1 {
					return d.corrupt("bool")
				}
				v.SetBool(b == 1)
				return nil
			},
		}
	case reflect.Int, reflect.Int64:
		return &typeCodec{
			enc: func(e *encoder, v reflect.Value) { e.b = binary.AppendVarint(e.b, v.Int()) },
			dec: func(d *decoder, v reflect.Value) error {
				n, err := d.varint()
				if err != nil || v.OverflowInt(n) {
					return d.corrupt("integer")
				}
				v.SetInt(n)
				return nil
			},
		}
	case reflect.Uint64:
		return &typeCodec{
			enc: func(e *encoder, v reflect.Value) { e.b = binary.AppendUvarint(e.b, v.Uint()) },
			dec: func(d *decoder, v reflect.Value) error {
				n, err := d.uvarint()
				if err != nil {
					return err
				}
				v.SetUint(n)
				return nil
			},
		}
	case reflect.Float64:
		return &typeCodec{
			enc: func(e *encoder, v reflect.Value) {
				e.b = binary.LittleEndian.AppendUint64(e.b, math.Float64bits(v.Float()))
			},
			dec: func(d *decoder, v reflect.Value) error {
				b, err := d.take(8)
				if err != nil {
					return err
				}
				v.SetFloat(math.Float64frombits(binary.LittleEndian.Uint64(b)))
				return nil
			},
		}
	case reflect.String:
		return &typeCodec{
			enc: func(e *encoder, v reflect.Value) {
				e.b = binary.AppendUvarint(e.b, uint64(v.Len()))
				if e.reserve(v.Len(), 1) {
					e.b = append(e.b, v.String()...)
				}
			},
			dec: func(d *decoder, v reflect.Value) error {
				n, err := d.length()
				if err != nil {
					return err
				}
				b, err := d.take(n)
				if err != nil {
					return err
				}
				if !d.budget.reserve(n, 1) {
					return ErrGenerationTooLarge
				}
				v.SetString(string(b))
				return nil
			},
		}
	case reflect.Pointer:
		elem := compile(t.Elem())
		return &typeCodec{
			enc: func(e *encoder, v reflect.Value) {
				if v.IsNil() {
					e.b = append(e.b, 0)
					return
				}
				if e.reserve(1, t.Elem().Size()) {
					e.b = append(e.b, 1)
					elem.enc(e, v.Elem())
				}
			},
			dec: func(d *decoder, v reflect.Value) error {
				b, err := d.byte()
				if err != nil || b > 1 {
					return d.corrupt("pointer")
				}
				if b == 0 {
					return nil
				}
				if !d.budget.reserve(1, t.Elem().Size()) {
					return ErrGenerationTooLarge
				}
				p := reflect.New(t.Elem())
				if err := elem.dec(d, p.Elem()); err != nil {
					return err
				}
				v.Set(p)
				return nil
			},
		}
	case reflect.Slice:
		elem := compile(t.Elem())
		// A nil slice is written as 0 and a slice of n elements as n+1.
		return &typeCodec{
			enc: func(e *encoder, v reflect.Value) {
				if v.IsNil() {
					e.b = append(e.b, 0)
					return
				}
				if !e.reserve(v.Len(), t.Elem().Size()) {
					return
				}
				e.b = binary.AppendUvarint(e.b, uint64(v.Len())+1)
				for i := 0; i < v.Len(); i++ {
					elem.enc(e, v.Index(i))
					if e.tooLarge() {
						return
					}
				}
			},
			dec: func(d *decoder, v reflect.Value) error {
				n, err := d.length()
				if err != nil {
					return err
				}
				if n == 0 {
					return nil
				}
				n--
				if !d.budget.reserve(n, t.Elem().Size()) {
					return ErrGenerationTooLarge
				}
				s := reflect.MakeSlice(t, n, n)
				for i := 0; i < n; i++ {
					if err := elem.dec(d, s.Index(i)); err != nil {
						return err
					}
				}
				v.Set(s)
				return nil
			},
		}
	case reflect.Struct:
		if t.NumField() == 0 {
			panic("snapshot: generation layout has an empty struct " + t.String())
		}
		fields := make([]*typeCodec, t.NumField())
		for i := range fields {
			if notCarried(t.Field(i)) {
				fields[i] = &typeCodec{
					enc: func(*encoder, reflect.Value) {},
					dec: func(*decoder, reflect.Value) error { return nil },
				}
				continue
			}
			if !t.Field(i).IsExported() {
				panic("snapshot: generation layout cannot set unexported field " + t.String() + "." + t.Field(i).Name)
			}
			fields[i] = compile(t.Field(i).Type)
		}
		return &typeCodec{
			enc: func(e *encoder, v reflect.Value) {
				for i, f := range fields {
					f.enc(e, v.Field(i))
					if e.tooLarge() {
						return
					}
				}
			},
			dec: func(d *decoder, v reflect.Value) error {
				for i, f := range fields {
					if err := f.dec(d, v.Field(i)); err != nil {
						return err
					}
				}
				return nil
			},
		}
	}
	panic("snapshot: generation layout cannot carry " + t.String())
}

// notCarried reports a field tagged `snapshot:"-"`; see the file doc.
func notCarried(f reflect.StructField) bool { return f.Tag.Get("snapshot") == "-" }

// A short length prefix can request a large backing array. Charge the
// decoded data on both sides so the scorer publishes only readable files.
type decodeBudget struct{ used uint64 }

func (b *decodeBudget) reserve(count int, width uintptr) bool {
	if width > 0 && uint64(count) > (maxDecodedBytes-b.used)/uint64(width) {
		return false
	}
	b.used += uint64(count) * uint64(width)
	return true
}

// Each tier builds its own indexes even when it shares measurements.
func (b *decodeBudget) snapshot(measurements, evaluations int) bool {
	return b.reserve(1, reflect.TypeFor[Snapshot]().Size()) &&
		b.reserve(measurements+evaluations, reflect.TypeFor[int64]().Size()+reflect.TypeFor[int]().Size())
}

type encoder struct {
	budget   decodeBudget
	b        []byte
	overflow bool
}

func (e *encoder) reserve(count int, width uintptr) bool {
	e.overflow = e.overflow || count > maxGenerationBytes-checksumSize-len(e.b) || !e.budget.reserve(count, width)
	return !e.overflow
}

func (e *encoder) tooLarge() bool { return e.overflow || len(e.b) > maxGenerationBytes-checksumSize }

type decoder struct {
	budget decodeBudget
	b      []byte
	off    int
}

func (d *decoder) corrupt(what string) error {
	return fmt.Errorf("%w: bad %s at payload byte %d", ErrCorrupt, what, d.off)
}

func (d *decoder) take(n int) ([]byte, error) {
	if n < 0 || n > len(d.b)-d.off {
		return nil, d.corrupt("length")
	}
	b := d.b[d.off : d.off+n]
	d.off += n
	return b, nil
}

func (d *decoder) byte() (byte, error) {
	b, err := d.take(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (d *decoder) uvarint() (uint64, error) {
	n, size := binary.Uvarint(d.b[d.off:])
	if size <= 0 {
		return 0, d.corrupt("varint")
	}
	d.off += size
	return n, nil
}

func (d *decoder) varint() (int64, error) {
	n, size := binary.Varint(d.b[d.off:])
	if size <= 0 {
		return 0, d.corrupt("varint")
	}
	d.off += size
	return n, nil
}

// length reads a string or slice length, which can never exceed the bytes
// left because every element takes at least one.
func (d *decoder) length() (int, error) {
	n, err := d.uvarint()
	if err != nil {
		return 0, err
	}
	if n > uint64(len(d.b)-d.off)+1 {
		return 0, d.corrupt("length")
	}
	return int(n), nil
}
