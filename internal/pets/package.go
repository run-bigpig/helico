package pets

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"slices"
)

var (
	baseAssets   = []string{"poses.webp", "walk.webp", "face.webp"}
	typingAssets = []string{"typing.webp", "typing-base.webp"}
	atlasSizes   = map[string][2]int{
		"poses.webp": {1024, 1024}, "walk.webp": {1024, 768}, "face.webp": {288, 80},
		"typing.webp": {512, 512}, "typing-base.webp": {512, 512},
	}
)

func assetNames(typing bool) []string {
	if typing {
		return slices.Concat(baseAssets, typingAssets)
	}
	return baseAssets
}

func previewSize(prefix string, data []byte) (int, int) {
	if prefix != "data:image/png;base64" {
		return webpSize(data)
	}
	if len(data) < 24 || string(data[:8]) != "\x89PNG\r\n\x1a\n" || string(data[12:16]) != "IHDR" {
		return 0, 0
	}
	return int(binary.BigEndian.Uint32(data[16:20])), int(binary.BigEndian.Uint32(data[20:24]))
}

func webpSize(data []byte) (int, int) {
	if len(data) < 30 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" ||
		uint64(binary.LittleEndian.Uint32(data[4:8]))+8 != uint64(len(data)) {
		return 0, 0
	}
	switch string(data[12:16]) {
	case "VP8X":
		if data[20]&2 == 0 {
			width := int(data[24]) | int(data[25])<<8 | int(data[26])<<16
			height := int(data[27]) | int(data[28])<<8 | int(data[29])<<16
			return width + 1, height + 1
		}
	case "VP8 ":
		return int(binary.LittleEndian.Uint16(data[26:28]) & 0x3fff), int(binary.LittleEndian.Uint16(data[28:30]) & 0x3fff)
	case "VP8L":
		if data[20] == 0x2f {
			bits := binary.LittleEndian.Uint32(data[21:25])
			return int(bits&0x3fff) + 1, int(bits>>14&0x3fff) + 1
		}
	}
	return 0, 0
}

func validDigest(data []byte, size int, digest string) bool {
	sum := sha256.Sum256(data)
	return len(data) == size && hex.EncodeToString(sum[:]) == digest
}

func validateAssets(m manifest, files map[string][]byte) error {
	for name, expected := range m.Assets {
		data := files[name]
		if !validDigest(data, expected.Size, expected.SHA256) {
			return errors.New("pet asset checksum mismatch")
		}
		width, height := webpSize(data)
		if atlasSizes[name] != [2]int{width, height} {
			return errors.New("pet atlas dimensions do not match format 1")
		}
	}
	return nil
}

func unpack(data []byte, entry catalogEntry) (manifest, map[string][]byte, error) {
	if len(data) > maxPackage || !validDigest(data, entry.Size, entry.SHA256) {
		return manifest{}, nil, errors.New("pet package checksum mismatch")
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return manifest{}, nil, err
	}
	files := make(map[string][]byte)
	var total uint64
	for _, file := range archive.File {
		limit := maxAsset
		if file.Name == "manifest.json" {
			limit = maxManifest
		} else if _, ok := atlasSizes[file.Name]; !ok {
			return manifest{}, nil, errors.New("unexpected file in pet package")
		}
		if _, exists := files[file.Name]; exists || !file.Mode().IsRegular() {
			return manifest{}, nil, errors.New("duplicate or non-regular file in pet package")
		}
		if file.UncompressedSize64 > uint64(limit) || total+file.UncompressedSize64 > maxPackage {
			return manifest{}, nil, errors.New("pet package is too large")
		}
		total += file.UncompressedSize64
		reader, err := file.Open()
		if err != nil {
			return manifest{}, nil, err
		}
		contents, err := readLimited(reader, int64(file.UncompressedSize64))
		reader.Close()
		if err != nil {
			return manifest{}, nil, err
		}
		files[file.Name] = contents
	}
	m, err := parseManifest(files["manifest.json"])
	if err != nil {
		return manifest{}, nil, err
	}
	if m.ID != entry.ID || m.Version != entry.Version {
		return manifest{}, nil, errors.New("pet package identity mismatch")
	}
	if len(files) != len(m.Assets)+1 {
		return manifest{}, nil, errors.New("pet package is incomplete or contains undeclared images")
	}
	if err := validateAssets(m, files); err != nil {
		return manifest{}, nil, err
	}
	return m, files, nil
}

func readLimited(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("pet resource is too large")
	}
	return data, err
}

func readFile(root *os.Root, name string, limit int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("invalid pet resource file")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readLimited(file, limit)
}
