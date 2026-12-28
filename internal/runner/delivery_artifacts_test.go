package runner

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testMain = "Manifest-Version: 1.0\r\nMain-Class: org.example.Laun\r\n cher\r\nStart-Class: org.example.App\r\n\r\n"

func fixtureJar(t *testing.T) []byte {
	return fixtureJarWith(t, testMain, []byte{0xca, 0xfe, 0xba, 0xbe, 0, 0, 0, 65, 0, 1})
}

func fixtureJarWith(t *testing.T, manifest string, class []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	f, err := z.Create("META-INF/MANIFEST.MF")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write([]byte(manifest)); err != nil {
		t.Fatal(err)
	}
	if class != nil {
		c, err := z.Create("org/example/Launcher.class")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = c.Write(class); err != nil {
			t.Fatal(err)
		}
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestDeliveryBuildArchive(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		kind       byte
	}{
		{"valid", "dist/assets/page.js", tar.TypeReg},
		{"outside", "../other", tar.TypeReg},
		{"absolute", "/dist/app", tar.TypeReg},
		{"relative", "dist/../app.jar", tar.TypeReg},
		{"alias", "dist//app", tar.TypeReg},
		{"secret", "dist/.env", tar.TypeReg},
		{"extra", "extra", tar.TypeReg},
		{"duplicate", "dist/index.html", tar.TypeReg},
		{"symlink", "dist/link", tar.TypeSymlink},
		{"hardlink", "dist/link", tar.TypeLink},
		{"fifo", "dist/pipe", tar.TypeFifo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			w := tar.NewWriter(&b)
			for _, h := range []tar.Header{{Name: "./app.jar", Typeflag: tar.TypeReg}, {Name: "./dist/index.html", Typeflag: tar.TypeReg}, {Name: tc.path, Typeflag: tc.kind}} {
				if err := w.WriteHeader(&h); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			err := unpackDeliveryBuild(&b, dir)
			if (err == nil) != (tc.name == "valid") {
				t.Fatalf("archive: %v", err)
			}
		})
	}
	if unpackDeliveryBuild(strings.NewReader(""), t.TempDir()) == nil {
		t.Fatal("missing build")
	}
}

func TestDeliveryArtifactBinding(t *testing.T) {
	ctx := context.Background()
	s := &testedService{dir: t.TempDir(), image: "image", browser: "browser"}
	s.scope.Commit = "version"
	dir := filepath.Join(s.dir, "out")
	index := filepath.Join(dir, "dist", "index.html")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Dir(index), 0700))
	must(os.WriteFile(index, []byte("index"), 0600))
	jar := filepath.Join(dir, "app.jar")
	must(os.WriteFile(jar, []byte("invalid"), 0600))
	if _, err := s.artifactDigest(ctx, "task"); err == nil {
		t.Fatal("invalid JAR")
	}
	must(os.WriteFile(jar, fixtureJar(t), 0600))
	var err error
	s.artifactSHA, err = s.artifactDigest(ctx, "task")
	must(err)
	must(s.checkArtifacts(ctx, "task"))
	reject := func(task string) {
		t.Helper()
		if s.checkArtifacts(ctx, task) == nil {
			t.Fatal("wrong build accepted")
		}
	}
	reject("other")
	for _, field := range []*string{&s.scope.Commit, &s.image, &s.browser} {
		saved := *field
		*field = "other"
		reject("task")
		*field = saved
	}
	must(os.WriteFile(index, []byte("alter"), 0600))
	reject("task")
	must(os.WriteFile(index, []byte("index"), 0600))
	must(s.checkArtifacts(ctx, "task"))
	extra := filepath.Join(dir, "extra")
	must(os.Link(index, extra))
	reject("task")
	must(os.Remove(extra))
	must(os.Remove(index))
	reject("task")
	must(os.Symlink(jar, index))
	reject("task")
	if _, err := s.build(ctx, application{Artifacts: "unknown"}, "task"); err == nil {
		t.Fatal("unknown format")
	}
}

func TestDeliveryReadiness(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nif [ \"$1\" = inspect ]; then echo \"$RUNNING\"; exit 0; fi\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	s := &testedService{id: "test"}
	t.Setenv("RUNNING", "false")
	if err := s.health(context.Background()); err == nil || !strings.Contains(err.Error(), "退出") {
		t.Fatal(err)
	}
	t.Setenv("RUNNING", "true")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := s.health(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if err := s.health(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestDeliveryArtifactRestart(t *testing.T) {
	if os.Getenv("LOOPFORGE_TEST_BROWSER") != "1" {
		t.Skip("isolated Docker fixture not requested")
	}
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	fixture := func() *testedService {
		s := &testedService{dir: t.TempDir(), image: os.Getenv("LOOPFORGE_DELIVERY_IMAGE"), browser: os.Getenv("AGENTFLOW_BROWSER_IMAGE"), port: 18493}
		if !imageDigest.MatchString(s.image) {
			t.Fatal("missing pinned fixture image")
		}
		s.scope.Commit = strings.Repeat("a", 40)
		t.Cleanup(func() { must(s.remove()) })
		for _, dir := range []string{"app", "data"} {
			must(os.Mkdir(filepath.Join(s.dir, dir), 0700))
		}
		must(os.WriteFile(filepath.Join(s.dir, "app", "input.jar"), fixtureJar(t), 0400))
		return s
	}
	s := fixture()
	app := application{Artifacts: "jar-dist", Build: []string{"sh", "-ec", "test ! -w /data; test ! -e /out/app.jar; mkdir /out/dist; cp input.jar /out/app.jar; echo ready >/out/dist/index.html"}, Serve: []string{"node", "-e", `
 const fs=require("fs")
 if(fs.readFileSync("/out/dist/index.html","utf8")!=="ready\n")process.exit(1)
 try{fs.writeFileSync("/out/unexpected","x");process.exit(1)}catch(e){if(e.code!=="EROFS")throw e}
 require("http").createServer((req,res)=>res.end("ok")).listen(18493,"127.0.0.1")`}}
	_, err := s.build(ctx, app, "task")
	must(err)
	for i := 0; i < 2; i++ {
		must(s.start(ctx, app.Serve, "task"))
		must(s.remove())
	}
	if err = s.start(ctx, app.Serve, "other"); err == nil {
		t.Fatal("cross-task restart")
	}
	// Cancelling the client during a running build must also reclaim its container.
	interrupted := fixture()
	abort, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := interrupted.build(abort, application{Artifacts: "jar-dist", Build: []string{"sleep", "60"}}, "task")
		done <- err
	}()
	var id string
	for until := time.Now().Add(10 * time.Second); time.Now().Before(until); {
		data, _ := os.ReadFile(filepath.Join(interrupted.dir, "build.cid"))
		id = strings.TrimSpace(string(data))
		if containerDigest.MatchString(id) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || !containerDigest.MatchString(id) {
		t.Fatalf("cancelled build: %v", err)
	}
	left, err := verificationCommand(ctx, nil, 512, "ps", "-aq", "--filter", "id="+id)
	must(err)
	if len(left) != 0 {
		interrupted.id = id
		t.Fatal("orphan build")
	}
	for _, script := range []string{"exit 7", "mkdir /out/dist; cp input.jar /out/app.jar; ln -s /app/input.jar /out/dist/index.html"} {
		bad := fixture()
		app.Build = []string{"sh", "-ec", script}
		if _, err = bad.build(ctx, app, "task"); err == nil || bad.artifactSHA != "" {
			t.Fatal("failed or unsafe build accepted")
		}
	}
}

func TestDeliveryJarEntry(t *testing.T) {
	for _, tc := range []struct {
		name, manifest string
		class          []byte
	}{
		{"empty", "", nil},
		{"metadata", "Manifest-Version: 1.0\n", nil},
		{"section", "Manifest-Version: 1.0\n\nName: x\nMain-Class: org.example.Launcher\n", nil},
		{"missing", testMain, nil},
		{"invalid", testMain, []byte("not a class")},
		{"path", "Main-Class: ../outside\n", nil},
		{"oversize", strings.Repeat("x", 65537), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fixtureJarWith(t, tc.manifest, tc.class)
			z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
			if err != nil {
				t.Fatal(err)
			}
			if checkJarEntry(z) == nil {
				t.Fatal("accepted invalid entry")
			}
		})
	}
}
