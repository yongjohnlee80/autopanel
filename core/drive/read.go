package drive

import "context"

// Source is what the drive's process is told of a file it may send: where
// its content is, and what opens it.
type Source struct {
	File    int64
	Name    string // the file's name now, for the answer's headers
	Content int64
	Object  string // the bucket's key to read
	Size    int64
	Chunk   int
	Format  int
	Key     []byte // the content's key, wrapped by the drive's key of generation KeyGen
	KeyGen  int
}

// Read decides a download: whether who, by that credential, may read the
// file now, and which content it is. content is 0 at the first question. While
// the bytes move the same question is asked again with the content that is
// being sent: a file whose content was replaced meanwhile is refused, for
// what is being sent is no longer that file's.
//
// A file that is not there, one that is hidden, a folder and a file of
// another content are one answer. The owner of a file in the trash is told
// so: it is restored before it is read.
//
// Decision: docs/decisions/drive.md#who-may-do-what
func (d *Drive) Read(ctx context.Context, who int64, by Credential, file, content int64) (out Source, err error) {
	err = d.store.View(ctx, func(r Reads) error {
		scope, ok := d.stands(r, who, by)
		if !ok {
			return ErrNotMember
		}
		at, err := find(r, who, file)
		if err != nil {
			return err
		}
		if !scope.Holds(at) {
			return ErrNotFound
		}
		out, err = source(r, at, content)
		return err
	})
	if err != nil {
		return Source{}, err
	}
	return out, nil
}

// source is the content of the file at a place that may be read; content is
// the one it must be, or 0.
func source(r Reads, at Place, content int64) (Source, error) {
	n := at.node()
	c, ok := r.Content(n.Content)
	switch {
	case n.IsFolder(), !ok, c.State != Whole, content != 0 && content != c.ID:
		return Source{}, ErrNotFound
	case at.InTrash():
		return Source{}, ErrTrashed
	}
	return Source{File: n.ID, Name: n.Name, Content: c.ID, Object: c.Object, Size: c.Size, Chunk: c.Chunk, Format: c.Format, Key: c.Key, KeyGen: c.KeyGen}, nil
}
