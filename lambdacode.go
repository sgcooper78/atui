package main

// Edit a zip-packaged Lambda's handler file, as the console's code editor does.

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
)

// handlerFile finds the source file a handler such as "src/app.handler" or
// "pkg.mod.handler" lives in.
func handlerFile(files []string, handler string) (string, error) {
	i := strings.LastIndex(handler, ".")
	if i < 0 {
		i = len(handler)
	}
	for _, base := range []string{handler[:i], strings.ReplaceAll(handler[:i], ".", "/")} {
		for _, ext := range []string{".py", ".mjs", ".js", ".cjs", ".rb", ".ts"} {
			if slices.Contains(files, base+ext) {
				return base + ext, nil
			}
		}
	}
	return "", fmt.Errorf("no editable source for handler %q (compiled runtime, or code in a layer). Files: %s",
		handler, strings.Join(files[:min(len(files), 20)], ", "))
}

// readEntry returns one file of a zip archive.
func readEntry(archive []byte, name string) (string, error) {
	r, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return "", err
	}
	f, err := r.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if len(b) > 1<<20 {
		return "", errors.New(name + " is over 1 MB, too big to edit here") // never edit a cut-off copy
	}
	return string(b), err
}

// replaceEntry copies the archive, swapping one existing file's content.
func replaceEntry(archive []byte, name, content string) ([]byte, error) {
	return rewriteZip(archive, name, &content, false)
}

// rewriteZip copies the archive with one file changed, deleted (nil content) or,
// when create is set, added. Every other entry is copied byte for byte, so
// permissions and binaries survive.
func rewriteZip(archive []byte, name string, content *string, create bool) ([]byte, error) {
	r, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	write := func(h *zip.FileHeader) error {
		h.Method = zip.Deflate
		dst, err := w.CreateHeader(h)
		if err == nil {
			_, err = io.WriteString(dst, *content)
		}
		return err
	}
	found := false
	for _, f := range r.File {
		if f.Name != name {
			if err := w.Copy(f); err != nil {
				return nil, err
			}
			continue
		}
		found = true
		if content != nil {
			h := f.FileHeader
			if err := write(&h); err != nil {
				return nil, err
			}
		}
	}
	if !found {
		if !create || content == nil {
			return nil, errors.New(name + " is no longer in the package")
		}
		h := &zip.FileHeader{Name: name}
		h.SetMode(0o644) // Lambda must be able to read it
		if err := write(h); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// lineDiff shows the block of lines that changed between the common start and end.
func lineDiff(original, edited string) (string, error) {
	a := strings.Split(strings.TrimSpace(original), "\n")
	b := strings.Split(strings.TrimSpace(edited), "\n")
	if slices.Equal(a, b) {
		return "", errors.New("no changes")
	}
	start := 0
	for start < min(len(a), len(b)) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA, endB = endA-1, endB-1
	}
	var out strings.Builder
	fmt.Fprintf(&out, "@@ line %d @@\n", start+1)
	for _, l := range a[start:endA] {
		out.WriteString("- " + l + "\n")
	}
	for _, l := range b[start:endB] {
		out.WriteString("+ " + l + "\n")
	}
	return out.String(), nil
}

type codePackage struct {
	archive           []byte
	handler, revision string
}

// fetchCode downloads a zip function's deployed package.
func fetchCode(ctx context.Context, cfg aws.Config, name string) (codePackage, error) {
	var p codePackage
	out, err := lambda.NewFromConfig(cfg).GetFunction(ctx, &lambda.GetFunctionInput{FunctionName: &name})
	if err != nil {
		return p, err
	}
	c := out.Configuration
	if string(c.PackageType) == "Image" {
		return p, errors.New("this function is a container image; its code is edited in the image")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, aws.ToString(out.Code.Location), nil)
	if err != nil {
		return p, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return p, errors.New("could not download the code package") // the error holds a signed URL
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return p, fmt.Errorf("downloading the code package: %s", res.Status)
	}
	// Lambda limits zip packages to 50 MB.
	p.archive, err = io.ReadAll(io.LimitReader(res.Body, 60<<20))
	p.handler, p.revision = aws.ToString(c.Handler), aws.ToString(c.RevisionId)
	return p, err
}

func editCodeAction(name string) action {
	var archive []byte
	var file, revision string
	return action{
		name: "Edit code",
		template: func(ctx context.Context, cfg aws.Config) (string, error) {
			code, err := fetchCode(ctx, cfg, name)
			if err != nil {
				return "", err
			}
			archive = code.archive
			r, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
			if err != nil {
				return "", err
			}
			var files []string
			for _, f := range r.File {
				files = append(files, path.Clean(f.Name))
			}
			if file, err = handlerFile(files, code.handler); err != nil {
				return "", err
			}
			revision = code.revision
			return readEntry(archive, file)
		},
		preview: func(original, input string) (string, error) {
			d, err := lineDiff(original, input)
			return "Upload new " + file + "\n\n" + d, err
		},
		sdk: func(ctx context.Context, cfg aws.Config, _, input string) (string, error) {
			updated, err := replaceEntry(archive, file, input+"\n")
			if err != nil {
				return "", err
			}
			// RevisionId makes AWS refuse if someone else changed the function meanwhile.
			_, err = lambda.NewFromConfig(cfg).UpdateFunctionCode(ctx, &lambda.UpdateFunctionCodeInput{
				FunctionName: &name, ZipFile: updated, RevisionId: &revision,
			})
			if err != nil {
				return "", err
			}
			return "Uploaded " + file + " to " + name + ".", nil
		},
	}
}
