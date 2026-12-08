package termservice

// byteRing is a fixed-capacity circular byte buffer used to retain recent raw
// PTY output for terminal/attach replay without corrupting multi-byte UTF-8 or
// ANSI sequences and without per-write heap growth once allocated.
type byteRing struct {
	buf   []byte
	start int
	size  int
	cap   int
}

func newByteRing(capacity int) *byteRing {
	if capacity <= 0 {
		capacity = DefaultReplayBytes
	}
	return &byteRing{cap: capacity}
}

// Write appends p to the ring, overwriting the oldest bytes if capacity is exceeded.
func (r *byteRing) Write(p []byte) {
	if len(p) == 0 || r.cap <= 0 {
		return
	}
	if r.buf == nil {
		r.buf = make([]byte, r.cap)
	}
	if len(p) >= r.cap {
		copy(r.buf, p[len(p)-r.cap:])
		r.start = 0
		r.size = r.cap
		return
	}

	writePos := (r.start + r.size) % r.cap
	first := min(len(p), r.cap-writePos)
	copy(r.buf[writePos:writePos+first], p[:first])
	if rem := len(p) - first; rem > 0 {
		copy(r.buf[:rem], p[first:])
	}

	if r.size+len(p) > r.cap {
		overflow := r.size + len(p) - r.cap
		r.start = (r.start + overflow) % r.cap
		r.size = r.cap
	} else {
		r.size += len(p)
	}
}

// Snapshot returns a chronological copy of all bytes currently retained in the ring.
func (r *byteRing) Snapshot() []byte {
	if r.size == 0 || r.buf == nil {
		return nil
	}
	out := make([]byte, r.size)
	first := min(r.size, r.cap-r.start)
	copy(out[:first], r.buf[r.start:r.start+first])
	if rem := r.size - first; rem > 0 {
		copy(out[first:], r.buf[:rem])
	}
	return out
}
