package workspace

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"testing"
)

func TestOpenClawImagePackages(t *testing.T) {
	const root = "home/.openclaw/npm/"
	const projects = "projects/openclaw-feishu-dc69f44688/node_modules/"
	const image = "/defaults/.openclaw/npm/" + projects
	const plugin = root + "node_modules/@openclaw/feishu"
	const dep = root + projects + "@types/node"
	limits := Limits{MaxFiles: 100, MaxBytes: 1024}
	ctx := context.Background()
	open := func() *os.Root {
		r, e := os.OpenRoot(t.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { r.Close() })
		return r
	}
	src, dst := open(), open()
	links := map[string]string{
		"home/.openclaw/plugin-skills/canvas":             "/usr/local/lib/node_modules/openclaw/dist/extensions/canvas/skills/canvas",
		"home/.openclaw/plugin-skills/browser-automation": "/usr/local/lib/node_modules/openclaw/dist/extensions/browser/skills/browser-automation",
		root + "node_modules/openclaw":                    "/usr/local/lib/node_modules/openclaw",
		plugin:                                            image + "@openclaw/feishu",
		dep:                                               image + "@types/node",
		root + projects + "yaml":                          image + "yaml",
	}
	for name, target := range links {
		if err := src.MkdirAll(path.Dir(name), 0750); err != nil {
			t.Fatal(err)
		}
		if err := src.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Archive(ctx, src, io.Discard, limits); !errors.Is(err, ErrArchive) {
		t.Fatal("generic archive allowed external links")
	}
	var buf bytes.Buffer
	result, err := ArchiveWithLayout(ctx, src, &buf, limits, OpenClawInstanceV1)
	if err != nil || result.Bytes != 0 {
		t.Fatal("expected only links and directories", result, err)
	}
	if _, err := RestoreWithLayout(ctx, dst, bytes.NewReader(buf.Bytes()), limits, true, OpenClawInstanceV1); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyWithLayout(ctx, dst, bytes.NewReader(buf.Bytes()), limits, true, OpenClawInstanceV1); err != nil {
		t.Fatal(err)
	}
	for name, target := range links {
		if got, e := dst.Readlink(name); e != nil || got != target {
			t.Fatal(name, got, e)
		}
	}
	for _, tc := range [][2]string{
		{"home/.openclaw/plugin-skills/canvas", links["home/.openclaw/plugin-skills/browser-automation"]},
		{"home/.openclaw/plugin-skills/custom", links["home/.openclaw/plugin-skills/canvas"]},
		{plugin, "/etc/passwd"},
		{plugin, image + "other"},
		{dep, image + "@types/other"},
		{dep, image + "../node_modules/@types/node"},
		{root + "projects/custom/node_modules/pkg", "/defaults/.openclaw/npm/projects/custom/node_modules/pkg"},
		{dep + "/file", image + "@types/node/file"},
		{"home/workspace/pkg", image + "yaml"},
		{root + "node_modules/openclaw", "/usr/local/lib/node_modules/openclaw/bin"},
	} {
		policy, err := NewCapturedArchiveValidator(OpenClawInstanceV1)
		if err != nil {
			t.Fatal(err)
		}
		if policy.Observe(&tar.Header{Name: tc[0], Linkname: tc[1], Typeflag: tar.TypeSymlink}) == nil {
			t.Fatal("accepted unexpected link", tc)
		}
	}
	policy, _ := NewCapturedArchiveValidator(OpenClawInstanceV1)
	if policy.Observe(&tar.Header{Name: dep, Linkname: links[dep], Typeflag: tar.TypeSymlink}) != nil || policy.Observe(&tar.Header{Name: dep + "/child", Typeflag: tar.TypeReg}) == nil {
		t.Fatal("expected image link but no files below it")
	}
}
