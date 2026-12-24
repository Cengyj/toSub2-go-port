//go:build !go1.27 || !goexperiment.jsonv2

package authmaterial

import "encoding/json"

func validProviderJSON(data []byte) bool {
	return json.Valid(data) && inspectDocument(data, 0, false, 10000) == nil
}

func inspectJSON(data []byte, depth int, rejectSessions bool) error {
	return inspectDocument(data, depth, rejectSessions, maxAuthDepth)
}

func decodeMetadata(data []byte, dst any, maxDepth int, collection *metadataCollection) error {
	return decodePortableMetadata(data, dst, maxDepth, collection)
}
