package dollcard

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"

	"github.com/Neon-Dolls/neondoll/Core/Skill"
	"github.com/Neon-Dolls/neondoll/DollState"
)

var (
	ErrInvalidArchive      = errors.New("dollcard: invalid archive")
	ErrUnsupportedRequired = errors.New("dollcard: unsupported required section")
)

// Archive is a validated card container. V1State is populated only for legacy
// cards; v2 payloads retain exact indexed bytes, including unknown sections.
type Archive struct {
	Parsed   ParsedIndex
	Index    *IndexV2
	Payloads map[string][]byte
	V1State  *dollstate.DollState
}

func DefaultImportBounds() ImportBounds {
	return ImportBounds{MaxSections: 64, MaxEntries: 4096, MaxDeclaredBytes: 64 << 20}
}

// ReadArchive validates a complete DollCard without applying any state.
func ReadArchive(reader io.ReaderAt, size int64, bounds ImportBounds) (*Archive, error) {
	zr, err := zip.NewReader(reader, size)
	if err != nil {
		return nil, fmt.Errorf("%w: open ZIP: %v", ErrInvalidArchive, err)
	}
	files := make(map[string]*zip.File, len(zr.File))
	for _, file := range zr.File {
		if file.FileInfo().IsDir() || !skill.SafeRelativePath(file.Name) || files[file.Name] != nil {
			return nil, ErrInvalidArchive
		}
		files[file.Name] = file
	}
	cardFile := files["card.json"]
	if cardFile == nil || cardFile.UncompressedSize64 > bounds.MaxDeclaredBytes {
		return nil, ErrInvalidArchive
	}
	card, err := readZIPEntry(cardFile, bounds.MaxDeclaredBytes)
	if err != nil {
		return nil, err
	}
	parsed, err := ParseContractIndex(card, bounds)
	if err != nil {
		return nil, err
	}
	if parsed.Version == 1 {
		if uint64(len(files)-1) > bounds.MaxEntries {
			return nil, ErrInvalidArchive
		}
		var legacyBytes uint64
		for path, file := range files {
			if path == "card.json" {
				continue
			}
			if file.UncompressedSize64 > bounds.MaxDeclaredBytes-legacyBytes {
				return nil, ErrInvalidArchive
			}
			data, readErr := readZIPEntry(file, bounds.MaxDeclaredBytes-legacyBytes)
			if readErr != nil {
				return nil, readErr
			}
			legacyBytes += uint64(len(data))
		}
		state, decodeErr := decodeZip(zr)
		if decodeErr != nil {
			return nil, decodeErr
		}
		return &Archive{Parsed: parsed, V1State: state}, nil
	}
	index := parsed.V2
	declared := make(map[string]ArchiveEntry)
	for _, section := range index.Sections {
		for _, entry := range section.Entries {
			declared[entry.Path] = entry
		}
	}
	if len(files) != len(declared)+1 {
		return nil, ErrInvalidArchive
	}
	payloads := make(map[string][]byte, len(declared))
	var decompressed uint64
	for path, entry := range declared {
		file := files[path]
		if file == nil || file.UncompressedSize64 != entry.Size || entry.Size > bounds.MaxDeclaredBytes-decompressed {
			return nil, ErrInvalidArchive
		}
		data, readErr := readZIPEntry(file, entry.Size)
		if readErr != nil || ValidateEntryData(entry, data) != nil {
			return nil, ErrInvalidArchive
		}
		decompressed += uint64(len(data))
		payloads[path] = data
	}
	return &Archive{Parsed: parsed, Index: index, Payloads: payloads}, nil
}

func readZIPEntry(file *zip.File, limit uint64) ([]byte, error) {
	if limit >= math.MaxInt64 {
		return nil, ErrInvalidArchive
	}
	stream, err := file.Open()
	if err != nil {
		return nil, ErrInvalidArchive
	}
	defer stream.Close()
	data, err := io.ReadAll(io.LimitReader(stream, int64(limit)+1))
	if err != nil || uint64(len(data)) > limit {
		return nil, ErrInvalidArchive
	}
	return data, nil
}

// WriteArchiveV2 emits a deterministic v2 ZIP after validating every indexed
// payload. Unknown index fields, sections, and bytes pass through unchanged.
func WriteArchiveV2(dst io.Writer, index IndexV2, payloads map[string][]byte, bounds ImportBounds) error {
	if err := index.Validate(bounds); err != nil {
		return err
	}
	preserved, err := PreserveIndexedPayloads(index, payloads)
	if err != nil || len(preserved) != len(payloads) {
		return ErrInvalidArchive
	}
	card, err := json.Marshal(index)
	if err != nil {
		return err
	}
	if uint64(len(card)) > bounds.MaxDeclaredBytes {
		return ErrInvalidArchive
	}
	zw := zip.NewWriter(dst)
	if err = writeZIPBytes(zw, "card.json", card); err != nil {
		return err
	}
	paths := make([]string, 0, len(preserved))
	for path := range preserved {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		if err = writeZIPBytes(zw, path, preserved[path]); err != nil {
			return err
		}
	}
	return zw.Close()
}

func writeZIPBytes(writer *zip.Writer, path string, data []byte) error {
	entry, err := writer.Create(path)
	if err != nil {
		return err
	}
	_, err = entry.Write(data)
	return err
}

// CopyArchiveV2 validates and re-emits a v2 card without interpreting optional
// or unknown section payloads.
func CopyArchiveV2(reader io.ReaderAt, size int64, dst io.Writer, bounds ImportBounds) error {
	archive, err := ReadArchive(reader, size, bounds)
	if err != nil {
		return err
	}
	if archive.Index == nil {
		return ErrInvalidArchive
	}
	return WriteArchiveV2(dst, *archive.Index, archive.Payloads, bounds)
}

func ReadArchiveBytes(data []byte, bounds ImportBounds) (*Archive, error) {
	return ReadArchive(bytes.NewReader(data), int64(len(data)), bounds)
}
