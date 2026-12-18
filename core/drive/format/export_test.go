package format

// WriterWithKey is a Writer whose content key is given, not made: for a test
// that needs two contents under one key, which New never makes, and for the
// vector whose object's bytes are fixed.
func WriterWithKey(s Shape, key []byte) (*Writer, error) {
	k, err := newSealer(s, key)
	return &Writer{key: k}, err
}

// ReaderWithKey is a Reader of a content whose key is given.
func ReaderWithKey(s Shape, key []byte) (*Reader, error) {
	k, err := newSealer(s, key)
	return &Reader{key: k}, err
}

const MaxSize = maxSize
