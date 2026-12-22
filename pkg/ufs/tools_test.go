package ufs

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The BSD tools makefs and fsck_ffs are the reference for format 2. They are
// found on the PATH, or in a container whose image is named by
// UFSD_UTILS_TOOLS_IMAGE (see doc/testing.md). Without them the tests that
// need them are skipped.

// runTool runs a BSD tool on files in dir and returns its output and exit
// code. Paths in args are relative to dir.
func runTool(t *testing.T, dir string, name string, args ...string) (string, int) {
	t.Helper()
	out, code := runToolBytes(t, dir, true, name, args...)
	return string(out), code
}

// runToolBytes is runTool with the choice of whether stderr is part of the
// output (not for a tool that writes file content to stdout).
func runToolBytes(t *testing.T, dir string, withStderr bool, name string, args ...string) ([]byte, int) {
	t.Helper()
	var cmd *exec.Cmd
	if img := os.Getenv("UFSD_UTILS_TOOLS_IMAGE"); img != "" {
		if _, err := exec.LookPath("docker"); err != nil {
			t.Skip("UFSD_UTILS_TOOLS_IMAGE is set but docker is not available")
		}
		a := []string{"run", "--rm", "-v", dir + ":/w", "-w", "/w",
			"-u", itoa(os.Getuid()) + ":" + itoa(os.Getgid()), img, name}
		cmd = exec.Command("docker", append(a, args...)...)
	} else {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s is not installed (set UFSD_UTILS_TOOLS_IMAGE, see doc/testing.md)", name)
		}
		cmd = exec.Command(name, args...)
		cmd.Dir = dir
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if withStderr {
		cmd.Stderr = &out
	}
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return out.Bytes(), code
}

func itoa(n int) string {
	var b [20]byte
	i := len(b)
	for ; n > 0 || i == len(b); n /= 10 {
		i--
		b[i] = byte('0' + n%10)
	}
	return string(b[i:])
}

// fsckffs runs fsck_ffs read-only on an image and fails the test unless it
// calls the file system clean.
func fsckffs(t *testing.T, path string) {
	t.Helper()
	out, code := runTool(t, filepath.Dir(path), "fsck_ffs", "-n", "-f", filepath.Base(path))
	if code != 0 || strings.Contains(out, "UNREF") || strings.Contains(out, "INCORRECT") {
		t.Fatalf("fsck_ffs exit %d:\n%s", code, out)
	}
}

// haveTool says whether a BSD tool can be run.
func haveTool(name string) bool {
	if os.Getenv("UFSD_UTILS_TOOLS_IMAGE") != "" {
		_, err := exec.LookPath("docker")
		return err == nil
	}
	_, err := exec.LookPath(name)
	return err == nil
}

// checkFS checks the consistency of an open image with the checks that
// exist for its format: our own volume check, and fsck_ffs for format 2 if
// it is available.
func checkFS(t *testing.T, fs FS) {
	t.Helper()
	switch v := fs.(type) {
	case *Image:
		fsck1(t, v)
	case *Image2:
		fsck2(t, v.Path())
		if haveTool("fsck_ffs") {
			fsckffs(t, v.Path())
		}
	}
}

// TestFsckffsDetectsDamage is the control for every test that uses fsck_ffs:
// it must refuse an image with one wrong link count, or a pass of the other
// tests would say nothing.
func TestFsckffsDetectsDamage(t *testing.T) {
	if !haveTool("fsck_ffs") {
		t.Skip("fsck_ffs is not available")
	}
	path := filepath.Join(t.TempDir(), "x.img")
	f, err := Create2(path, 4<<20, CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f.CreateFile("/a", []byte("hello"))
	f.Close()
	fsckffs(t, path) // clean as written

	f, _ = Open2(path, false)
	d, _ := f.readInode(3)
	d.NLink = 5
	f.writeInode(3, d)
	f.Close()
	out, code := runTool(t, filepath.Dir(path), "fsck_ffs", "-n", "-f", filepath.Base(path))
	if code == 0 || !strings.Contains(out, "LINK COUNT") {
		t.Fatalf("fsck_ffs accepted a wrong link count (exit %d):\n%s", code, out)
	}
}
