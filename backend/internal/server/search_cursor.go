package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
)

// Cursors are valid within one API process lifetime. Only the sort tuple
// leaves the server. Query content is authenticated, never embedded.
var searchKey = []byte(randomToken())

func signSearchCursor(params, position any) string {
	data, _ := json.Marshal(position)
	mac := hmac.New(sha256.New, searchKey)
	_ = json.NewEncoder(mac).Encode(params)
	mac.Write(data)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(data))
}

func readSearchCursor(cursor string, params, position any) error {
	data, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || len(data) <= sha256.Size || len(data) > 1024 {
		return invalid
	}
	if err = json.Unmarshal(data[:len(data)-sha256.Size], position); err != nil || !hmac.Equal([]byte(cursor), []byte(signSearchCursor(params, position))) {
		return invalid
	}
	return nil
}
