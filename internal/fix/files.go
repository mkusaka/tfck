package fix

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hjson "github.com/hashicorp/hcl/v2/json"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/zclconf/go-cty/cty"
)

type lineIndex struct {
	src    []byte
	starts []int
}

func positions(src []byte) lineIndex {
	p := lineIndex{src, []int{0}}
	for i, b := range src {
		if b == '\n' {
			p.starts = append(p.starts, i+1)
		}
	}
	return p
}

func (p lineIndex) offset(line, col int) (int, bool) {
	if line < 1 || line > len(p.starts) || col < 1 {
		return 0, false
	}
	a, z := p.starts[line-1], len(p.src)
	if line < len(p.starts) {
		z = p.starts[line] - 1
	}
	for range col - 1 {
		if a >= z {
			return 0, false
		}
		_, n := utf8.DecodeRune(p.src[a:z])
		a += n
	}
	return a, true
}

func (p lineIndex) span(r analysis.Location) (Span, bool) {
	a, ok := p.offset(r.Line, r.Column)
	b, ok2 := p.offset(r.EndLine, r.EndColumn)
	return Span{a, b}, ok && ok2 && a <= b
}

func (p lineIndex) position(offset int) (line, column int) {
	offset = min(len(p.src), max(0, offset))
	line, found := slices.BinarySearch(p.starts, offset)
	if found {
		return line + 1, 1
	}
	return line, 1 + utf8.RuneCount(p.src[p.starts[line-1]:offset])
}

func configPath(name string) bool {
	if !fs.ValidPath(name) || !filepath.IsLocal(filepath.FromSlash(name)) || strings.ContainsAny(name, ":\\") || strings.IndexFunc(name, unicode.IsControl) >= 0 ||
		!strings.HasSuffix(name, ".tf") && !strings.HasSuffix(name, ".tf.json") {
		return false
	}
	return !slices.Contains(strings.Split(name, "/"), ".terraform")
}

func configTail(name string) string {
	for strings.HasPrefix(name, "../") {
		name = name[3:]
	}
	return name
}

// Only a source chain of ./ or ../ module calls makes a directory writable.
// An installed module manifest can point anywhere, not just into .terraform.
func localDirs(ctx context.Context, sources map[string][]byte, inputs map[string]bool) map[string]bool {
	files := map[string][]string{}
	for name := range sources {
		if configPath(configTail(name)) && !inputs[name] {
			dir := filepath.Dir(filepath.FromSlash(name))
			files[dir] = append(files[dir], name)
		}
	}
	local := map[string]bool{".": true}
	queue := []string{"."}
	modules := &hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "module", LabelNames: []string{"name"}}}}
	for len(queue) != 0 && ctx.Err() == nil {
		dir := queue[0]
		queue = queue[1:]
		for _, name := range files[dir] {
			var f *hcl.File
			if strings.HasSuffix(name, ".json") {
				f, _ = hjson.Parse(sources[name], name)
			} else {
				f, _ = hclsyntax.ParseConfig(sources[name], name, hcl.InitialPos)
			}
			if f == nil || f.Body == nil {
				continue
			}
			body, _, _ := f.Body.PartialContent(modules)
			for _, b := range body.Blocks {
				attrs, _ := b.Body.JustAttributes()
				if a := attrs["source"]; a != nil {
					v, ds := a.Expr.Value(nil)
					if ds.HasErrors() || !v.IsKnown() || v.IsNull() || v.Type() != cty.String {
						continue
					}
					source := v.AsString()
					if strings.HasPrefix(source, "./") || strings.HasPrefix(source, "../") {
						child := filepath.Join(dir, source)
						if !local[child] && len(files[child]) != 0 {
							local[child] = true
							queue = append(queue, child)
						}
					}
				}
			}
		}
	}
	return local
}

// Write checks all originals before replacing any file. Each replacement is
// atomic on platforms with atomic rename; this is not a multi-file transaction.
func (r Result) Write(ctx context.Context, path string) error {
	if len(r.changes) == 0 {
		return nil
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return errors.New("cannot open fix root")
	}
	defer root.Close()
	names := slices.Sorted(maps.Keys(r.changes))
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !configPath(name) || !strings.HasSuffix(name, ".tf") {
			return errors.New("cannot write non-Terraform source")
		}
		if err := withParent(root, name, func(dir *os.Root, base string) error {
			_, err := checkedFile(dir, base, r.original[name])
			return err
		}); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := withParent(root, name, func(dir *os.Root, base string) error {
			return replaceFile(ctx, dir, base, r.original[name], apply(r.original[name], r.changes[name]))
		}); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func withParent(root *os.Root, name string, fn func(*os.Root, string) error) error {
	parts := strings.Split(name, "/")
	parent := root
	for _, part := range parts[:len(parts)-1] {
		st, err := parent.Lstat(part)
		if err != nil || !st.IsDir() {
			return errors.New("cannot write through non-directory or symlink")
		}
		sub, err := parent.OpenRoot(part)
		if err != nil {
			return errors.New("cannot open source directory")
		}
		defer sub.Close()
		opened, err := sub.Stat(".")
		if err != nil || !os.SameFile(st, opened) {
			return errors.New("source directory changed before writing")
		}
		parent = sub
	}
	return fn(parent, parts[len(parts)-1])
}

func checkedFile(dir *os.Root, base string, original []byte) (os.FileInfo, error) {
	info, err := dir.Lstat(base)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("source is not a regular file")
	}
	if info.Mode().Perm()&0222 == 0 {
		return nil, errors.New("source is read-only")
	}
	file, err := dir.OpenFile(base, os.O_RDWR, 0)
	if err != nil {
		return nil, errors.New("cannot open source for writing")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("source changed before writing")
	}
	data, err := io.ReadAll(file)
	if err != nil || !bytes.Equal(data, original) {
		return nil, errors.New("source changed before writing")
	}
	return info, nil
}

func replaceFile(ctx context.Context, dir *os.Root, base string, original, updated []byte) error {
	info, err := checkedFile(dir, base, original)
	if err != nil {
		return err
	}
	name := ".tfck-fix-" + rand.Text()
	f, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("cannot create temporary file")
	}
	defer dir.Remove(name)
	_, writeErr := f.Write(updated)
	modeErr := f.Chmod(info.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky))
	closeErr := f.Close()
	if writeErr != nil || modeErr != nil || closeErr != nil {
		return errors.New("cannot prepare replacement file")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	now, err := checkedFile(dir, base, original)
	if err != nil || now.Mode() != info.Mode() || !os.SameFile(info, now) {
		return errors.New("source changed before writing")
	}
	if dir.Rename(name, base) != nil {
		return errors.New("cannot replace source file")
	}
	return nil
}
