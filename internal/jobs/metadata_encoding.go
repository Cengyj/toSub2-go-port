package jobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"time"

	"github.com/klauspost/compress/s2"

	"tosub2-go-port/internal/store"
)

// metadataBlock is local to one manager. Only ordinary v2 JSON is written.
type metadataBlock struct {
	data     []byte
	size     int
	checksum uint32
}

var errInvalidProjection = errors.New("cached job metadata verification failed")

// encodeMetadata reproduces MarshalIndent's v2 layout including its final
// newline. Only fixed delimiters are assembled here. Each row is produced by
// encodedJob, and all dynamic values still pass through encoding/json.
func encodeMetadata(rows []metadataBlock, trash []map[string]any, updated time.Time, limit int64) ([]byte, error) {
	retained, err := json.MarshalIndent(trash, "  ", "  ")
	if err != nil {
		return nil, err
	}
	stamp, err := updated.MarshalJSON()
	if err != nil {
		return nil, err
	}
	const (
		head     = "{\n  \"jobs\": ["
		indent   = "\n    "
		endRows  = "\n  "
		trashKey = "],\n  \"trash\": "
		timeKey  = ",\n  \"updated_at\": "
		tail     = ",\n  \"version\": 2\n}\n"
	)
	size := int64(len(head) + len(trashKey) + len(retained) + len(timeKey) + len(stamp) + len(tail))
	if len(rows) > 0 {
		size += int64(len(endRows) + len(rows) - 1)
	}
	for _, row := range rows {
		n, err := s2.DecodedLen(row.data)
		if err != nil || n < 2 || n != row.size {
			return nil, errInvalidProjection
		}
		size += int64(len(indent) + n)
	}
	if size > limit {
		return nil, fmt.Errorf("%w: %d bytes", store.ErrJSONTooLarge, limit)
	}
	out := make([]byte, 0, size)
	out = append(out, head...)
	for i, row := range rows {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, indent...)
		raw, err := s2.Decode(out[len(out):], row.data)
		if err != nil || len(raw) != row.size || crc32.ChecksumIEEE(raw) != row.checksum {
			return nil, errInvalidProjection
		}
		out = out[:len(out)+len(raw)]
	}
	if len(rows) > 0 {
		out = append(out, endRows...)
	}
	out = append(out, trashKey...)
	out = append(out, retained...)
	out = append(out, timeKey...)
	out = append(out, stamp...)
	return append(out, tail...), nil
}
