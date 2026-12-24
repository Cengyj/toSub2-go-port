package replenish

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/klauspost/compress/zstd"

	"tosub2-go-port/internal/authmaterial"
)

// Only a complete observation and the cumulative inspection index may
// exceed the ordinary JSON size. A distinct string schema prevents an older
// integer-schema reader from silently interpreting an empty set of evidence.
const (
	maxExpandedMetadata     = 128 << 20
	packedObservationSchema = "observation-zstd-v1"
	packedInspectionSchema  = "inspection-zstd-v1"
)

type packedMetadata struct {
	Schema string
	SHA256 string
	Data   []byte
}

func packMetadata(data []byte, schema string) ([]byte, error) {
	if len(data) <= maxMetadataSize || len(data) > maxExpandedMetadata {
		return nil, ErrWrite
	}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedFastest),
		zstd.WithLowerEncoderMem(true), zstd.WithEncoderCRC(true))
	if err != nil {
		return nil, ErrWrite
	}
	block := enc.EncodeAll(data, nil)
	enc.Close()
	// JSON represents []byte as base64. Reject an oversized block before
	// constructing an additional copy of its encoded representation.
	if len(block) > maxMetadataSize*3/4 {
		return nil, ErrWrite
	}
	sum := sha256.Sum256(block)
	packed, err := json.Marshal(packedMetadata{schema, hex.EncodeToString(sum[:]), block})
	if err != nil || len(packed) > maxMetadataSize {
		return nil, ErrWrite
	}
	return packed, nil
}

func unpackMetadata(data []byte, schema string) ([]byte, error) {
	if !bytes.HasPrefix(data, []byte(`{"Schema":"`)) {
		return data, nil
	}
	var env packedMetadata
	if authmaterial.DecodeMetadata(data, &env) != nil || env.Schema != schema {
		return nil, ErrStorage
	}
	// Check the entire frame, including its declared length, before using
	// it for allocation. The zstd checksum also verifies the decoded bytes.
	sum := sha256.Sum256(env.Data)
	var h zstd.Header
	if env.SHA256 != hex.EncodeToString(sum[:]) || h.Decode(env.Data) != nil || !h.HasFCS || !h.HasCheckSum ||
		h.FrameContentSize <= maxMetadataSize || h.FrameContentSize > maxExpandedMetadata {
		return nil, ErrStorage
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true),
		zstd.WithDecoderMaxMemory(maxExpandedMetadata), zstd.WithDecodeAllCapLimit(true))
	if err != nil {
		return nil, ErrStorage
	}
	defer dec.Close()
	plain, err := dec.DecodeAll(env.Data, make([]byte, 0, int(h.FrameContentSize)))
	if err != nil || uint64(len(plain)) != h.FrameContentSize {
		return nil, ErrStorage
	}
	return plain, nil
}
