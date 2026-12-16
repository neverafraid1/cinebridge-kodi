// Package progress defines conflict-safe playback updates.
package progress

// Snapshot contains server state as observed immediately before a playback.
type Snapshot struct {
	Offset     int64 `json:"offset"`
	Count      int   `json:"count"`
	LastViewed int64 `json:"lastViewed"`
}
type Record struct {
	ID       string   `json:"id"`
	Scope    string   `json:"-"`
	Server   string   `json:"-"`
	Title    string   `json:"title,omitempty"`
	Key      string   `json:"key"`
	State    string   `json:"state"`
	Seq      int64    `json:"seq"`
	Offset   int64    `json:"offset"`
	Duration int64    `json:"duration"`
	Base     Snapshot `json:"-"`
	Conflict bool     `json:"conflict"`
}

func (s Snapshot) Equal(other Snapshot) bool {
	return s.Offset == other.Offset && s.Count == other.Count && s.LastViewed == other.LastViewed
}
