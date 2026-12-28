package gitimport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// objects reads git blobs through two long-running git processes, because
// starting one for each file would dominate the time an import takes.
type objects struct {
	git     gitDir
	sizes   *process
	content *process
}

func (g gitDir) objects(ctx context.Context) (*objects, error) {
	sizes, err := g.start(ctx, nil, "cat-file", "--batch-check")
	if err != nil {
		return nil, err
	}
	content, err := g.start(ctx, nil, "cat-file", "--batch")
	if err != nil {
		sizes.close()
		return nil, err
	}
	return &objects{git: g, sizes: sizes, content: content}, nil
}

func (o *objects) close() {
	o.sizes.close()
	o.content.close()
}

// request asks for one blob and reads the line that describes it.
func request(p *process, blob string) (size int64, err error) {
	p.stdin.WriteString(blob + "\n")
	if err := p.stdin.Flush(); err != nil {
		return 0, p.ended(err)
	}
	line, err := p.stdout.ReadString('\n')
	if err != nil {
		return 0, p.ended(err)
	}
	fields := strings.Fields(line)
	if len(fields) == 2 && fields[1] == "missing" {
		return 0, fmt.Errorf("the git repository is damaged: blob %s is missing", blob)
	}
	if len(fields) != 3 || fields[1] != "blob" {
		return 0, fmt.Errorf("the git repository is damaged: expected blob %s, found %q", blob, line)
	}
	return strconv.ParseInt(fields[2], 10, 64)
}

func (o *objects) size(blob string) (int64, error) { return request(o.sizes, blob) }

// copy writes a blob's content to w.
func (o *objects) copy(w io.Writer, blob string) error {
	size, err := request(o.content, blob)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(w, o.content.stdout, size); err != nil {
		return o.content.ended(err)
	}
	if _, err := o.content.stdout.Discard(1); err != nil { // a line break follows
		return o.content.ended(err)
	}
	return nil
}

// open reads one blob in a process of its own, so it may be used alongside
// anything else.
func (g gitDir) open(ctx context.Context, blob string) (io.ReadCloser, error) {
	p, err := g.start(ctx, strings.NewReader(""), "cat-file", "blob", blob)
	if err != nil {
		return nil, err
	}
	return &blobReader{p}, nil
}

type blobReader struct{ p *process }

func (r *blobReader) Read(b []byte) (int, error) {
	n, err := r.p.stdout.Read(b)
	if errors.Is(err, io.EOF) {
		// Git may have failed partway, which must not look like a short file.
		if err := r.p.wait(); err != nil {
			return n, gitError(r.p.cmd, &r.p.stderr, err)
		}
	}
	return n, err
}

func (r *blobReader) Close() error {
	r.p.close()
	return nil
}
