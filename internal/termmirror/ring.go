package termmirror

// ring keeps the newest RingBytes of a bench's mirrored output, addressed by
// absolute offsets that count every mirrored byte since the hub was made.
// The buffer is allocated on the first write, so a bench that is never
// watched costs nothing.
type ring struct {
	buf   []byte
	end   int64 // offset just past the newest byte
	floor int64 // no byte before it continues into the bytes after it
}

// start is the offset of the oldest byte the ring still holds that runs
// on, without a break, to the newest.
func (r *ring) start() int64 {
	s := r.floor
	if r.end-RingBytes > s {
		s = r.end - RingBytes
	}
	return s
}

// skip records that output went unmirrored: the offsets jump by one and
// nothing older stays readable, so a reader with an older cursor gets a gap
// instead of output stitched across the break.
func (r *ring) skip() {
	r.end++
	r.floor = r.end
}

func (r *ring) write(p []byte) {
	if len(p) == 0 {
		return
	}
	if r.buf == nil {
		r.buf = make([]byte, RingBytes)
	}
	r.end += int64(len(p))
	if len(p) > RingBytes {
		p = p[len(p)-RingBytes:]
	}
	at := int((r.end - int64(len(p))) % RingBytes)
	n := copy(r.buf[at:], p)
	copy(r.buf, p[n:])
}

// read copies up to max bytes starting at offset from, which must lie in
// [start, end].
func (r *ring) read(from int64, max int) []byte {
	n := r.end - from
	if n > int64(max) {
		n = int64(max)
	}
	if n <= 0 {
		return nil
	}
	out := make([]byte, n)
	at := int(from % RingBytes)
	k := copy(out, r.buf[at:])
	copy(out[k:], r.buf)
	return out
}
