package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "ufsd-utils-test")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "ufsd-utils")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// run runs the tool and returns its output; it fails the test on a nonzero
// exit unless wantFail.
func run(t *testing.T, wantFail bool, args ...string) string {
	t.Helper()
	cmd := exec.Command(binary, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if (err != nil) != wantFail {
		t.Fatalf("ufsd-utils %s: %v\n%s", strings.Join(args, " "), err, out.String())
	}
	return out.String()
}

func TestCreateDefaultsToFormat2(t *testing.T) {
	img := filepath.Join(t.TempDir(), "a.img")
	out := run(t, false, "create", img, "--size", "4M")
	if !strings.Contains(out, "format 2") {
		t.Errorf("create without --format did not say format 2:\n%s", out)
	}
	if info := run(t, false, "info", img); !strings.Contains(info, "Format:          2 (UFS1") {
		t.Errorf("info:\n%s", info)
	}
}

func TestCreateFormat1(t *testing.T) {
	img := filepath.Join(t.TempDir(), "a.img")
	run(t, false, "create", img, "--size", "2M", "--format", "1", "--owner", "ULF")
	if info := run(t, false, "info", img); !strings.Contains(info, "Format:          1 (UFS370") || !strings.Contains(info, "ULF") {
		t.Errorf("info:\n%s", info)
	}
}

func TestCreateOptionsOfTheOtherFormat(t *testing.T) {
	img := filepath.Join(t.TempDir(), "a.img")
	for _, args := range [][]string{
		{"create", img, "--owner", "X"},
		{"create", img, "--group", "X"},
		{"create", img, "--inodes", "20"},
		{"create", img, "--format", "1", "--uid", "5"},
		{"create", img, "--format", "1", "--fragsize", "512"},
		{"create", img, "--format", "3"},
		{"create", img, "--blksize", "512"},
		{"create", img, "--format", "1", "--blksize", "3000"},
		{"create", img, "--format", "1", "--inodes", "90"},
		{"create", img, "--format", "1", "--inodes", "0.5"},
	} {
		if out := run(t, true, args...); !strings.Contains(out, "error:") {
			t.Errorf("%v: no error message:\n%s", args, out)
		}
		if _, err := os.Stat(img); err == nil {
			t.Errorf("%v: left an image behind", args)
			os.Remove(img)
		}
	}
}

// The commands do the same on both formats.
func TestCommandsOnBothFormats(t *testing.T) {
	for _, format := range []string{"1", "2"} {
		t.Run("format"+format, func(t *testing.T) {
			dir := t.TempDir()
			img := filepath.Join(dir, "a.img")
			run(t, false, "create", img, "--size", "8M", "--format", format)
			run(t, false, "mkdir", "-p", img+":/web/css")
			src := filepath.Join(dir, "index.html")
			os.WriteFile(src, []byte("<html>\n</html>\n"), 0644)
			run(t, false, "cp", src, img+":/web/index.html")
			run(t, false, "cp", "-b", src, img+":/web/raw")
			run(t, false, "ln", "-s", "index.html", img+":/web/default.html")
			run(t, false, "mv", img+":/web/raw", img+":/web/css/")

			ls := run(t, false, "ls", "-l", img+":/web")
			for _, want := range []string{"index.html", "css", "default.html -> index.html", "lrwx"} {
				if !strings.Contains(ls, want) {
					t.Errorf("ls -l /web lacks %q:\n%s", want, ls)
				}
			}
			if got := run(t, false, "cat", img+":/web/index.html"); got != "<html>\n</html>\n" {
				t.Errorf("cat = %q", got)
			}
			out := filepath.Join(dir, "out.html")
			run(t, false, "cp", img+":/web/index.html", out)
			if b, _ := os.ReadFile(out); string(b) != "<html>\n</html>\n" {
				t.Errorf("cp out = %q", b)
			}
			if got := run(t, false, "ls", img+":/web/css"); !strings.Contains(got, "raw") {
				t.Errorf("mv into a directory:\n%s", got)
			}
			run(t, true, "mv", img+":/web/nothing", img+":/web/x")
			run(t, true, "rmdir", img+":/web")
			run(t, false, "rm", img+":/web/default.html")
			run(t, false, "rm", "-r", img+":/web")
			if got := strings.Fields(run(t, false, "ls", img)); len(got) != 2 { // . and ..
				t.Errorf("root after rm -r: %v", got)
			}
		})
	}
}

func TestInfoOfNonImage(t *testing.T) {
	f := filepath.Join(t.TempDir(), "zeros")
	os.WriteFile(f, make([]byte, 65536), 0644)
	if out := run(t, true, "info", f); !strings.Contains(out, "not a UFS image") {
		t.Errorf("info of zeros:\n%s", out)
	}
}

func TestConvertCommand(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.img")
	nw := filepath.Join(dir, "new.img")
	run(t, false, "create", old, "--size", "6M", "--format", "1", "--owner", "IBMUSER", "--group", "STAFF")
	run(t, false, "mkdir", "-p", old+":/web/css")
	src := filepath.Join(dir, "index.html")
	os.WriteFile(src, []byte("<html>\n</html>\n"), 0644)
	run(t, false, "cp", src, old+":/web/index.html")
	run(t, false, "ln", "-s", "index.html", old+":/web/default.html")

	// no passwd file: the names are refused, and nothing is written
	if out := run(t, true, "convert", old, nw); !strings.Contains(out, "owner IBMUSER") || !strings.Contains(out, "group STAFF") {
		t.Errorf("convert without a passwd file:\n%s", out)
	}
	if _, err := os.Stat(nw); err == nil {
		t.Fatal("a refused conversion left an image")
	}

	pw := filepath.Join(dir, "passwd")
	gr := filepath.Join(dir, "group")
	os.WriteFile(pw, []byte("ibmuser:x:1001:100::/u/ibmuser:/bin/sh\n"), 0644)
	os.WriteFile(gr, []byte("staff:x:200:\n"), 0644)
	out := run(t, false, "convert", "--passwd", pw, "--group", gr, old, nw)
	for _, want := range []string{"Directories:     2", "Files:           1", "Symbolic links:  1", "Done."} {
		if !strings.Contains(out, want) {
			t.Errorf("convert output lacks %q:\n%s", want, out)
		}
	}
	if info := run(t, false, "info", nw); !strings.Contains(info, "Format:          2") || !strings.Contains(info, "uid 1001, gid 200") {
		t.Errorf("info of the copy:\n%s", info)
	}
	ls := run(t, false, "ls", "-l", nw+":/web")
	if !strings.Contains(ls, "default.html -> index.html") || !strings.Contains(ls, "1001") {
		t.Errorf("ls -l of the copy:\n%s", ls)
	}
	if got := run(t, false, "cat", nw+":/web/index.html"); got != "<html>\n</html>\n" {
		t.Errorf("cat of the copy = %q", got)
	}

	// refusals: existing destination, a format 2 source, missing arguments
	if out := run(t, true, "convert", "--passwd", pw, "--group", gr, old, nw); !strings.Contains(out, "already exists") {
		t.Errorf("existing destination:\n%s", out)
	}
	if out := run(t, true, "convert", "--passwd", pw, nw, filepath.Join(dir, "x.img")); !strings.Contains(out, "convert reads format 1") {
		t.Errorf("format 2 source:\n%s", out)
	}
	run(t, true, "convert", old)
	os.WriteFile(pw, []byte("broken\n"), 0644)
	if out := run(t, true, "convert", "--passwd", pw, old, filepath.Join(dir, "y.img")); !strings.Contains(out, "line 1") {
		t.Errorf("broken passwd file:\n%s", out)
	}
	if out := run(t, false, "convert", "--nobody", old, filepath.Join(dir, "z.img")); !strings.Contains(out, "65534") {
		t.Errorf("--nobody:\n%s", out)
	}
}
