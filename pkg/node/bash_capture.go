package node

// bashCapture keeps the first limit bytes written to it and discards the rest.
// It never refuses a write: a short write would stop the copy and leave the
// command blocked on a full pipe.
type bashCapture struct {
	limit      int
	buf        []byte
	overflowed bool
}

func (c *bashCapture) Write(p []byte) (int, error) {
	room := c.limit - len(c.buf)
	switch {
	case len(p) <= room:
		c.buf = append(c.buf, p...)
	case room > 0:
		c.buf = append(c.buf, p[:room]...)
		c.overflowed = true
	default:
		c.overflowed = len(p) > 0 || c.overflowed
	}
	return len(p), nil
}
