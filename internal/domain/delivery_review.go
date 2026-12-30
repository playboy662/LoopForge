package domain

// A batch is a server receipt. Paths and checksums refer to the original files,
// never to rendered previews or text copied out of an approval message.
type ReviewFile struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
}
type ReviewBatch struct {
	NoUI             bool         `json:"noUI,omitempty"`
	Kind             string       `json:"kind"`
	Digest           string       `json:"digest"`
	Files            []ReviewFile `json:"files"`
	NoDatabaseChange bool         `json:"noDatabaseChange,omitempty"`
	Accepted         bool         `json:"accepted,omitempty"`
}
type ReviewChoice struct {
	Digest string       `json:"digest"`
	Files  []ReviewFile `json:"files"`
}
