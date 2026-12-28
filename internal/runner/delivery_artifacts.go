package runner

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Only the opt-in build sees a writable /out. It lives in bounded tmpfs.
// Keep argv separate from the shell program and reserve stdout for the archive.
const exportDeliveryBuild = `
set -eu
timeout 120 "$@" >&2
cd /out
bad=$(find . ! -type d ! -type f -print -quit)
test -z "$bad"
exec tar -cf - .
`

const maxDeliveryBuild = 256 << 20

func (s *testedService) build(ctx context.Context, app application, task string) ([]byte, error) {
	args := append(isolatedArgs("none"), "--rm", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "--mount", "type=bind,src="+filepath.Join(s.dir, "app")+",dst=/app,readonly", "-w", "/app")
	if app.Artifacts == "" {
		args = append(args, "--entrypoint", "timeout", s.image, "120")
		return verificationCommand(ctx, nil, 1<<20, append(args, app.Build...)...)
	}
	if app.Artifacts != "jar-dist" || task == "" {
		return nil, errors.New("无效构建产物约定")
	}
	dir := filepath.Join(s.dir, "out")
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, err
	}
	cid := filepath.Join(s.dir, "build.cid")
	args = append(args, "--cidfile", cid, "--tmpfs", fmt.Sprintf("/out:rw,nosuid,nodev,noexec,size=256m,nr_inodes=8192,uid=%d,gid=%d,mode=0700", os.Getuid(), os.Getgid()), "--entrypoint", "sh", s.image, "-c", exportDeliveryBuild, "build")
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", append(args, app.Build...)...)
	log := &limitedOutput{max: 1 << 20}
	cmd.Stderr = log
	cmd.WaitDelay = time.Second
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	err = unpackDeliveryBuild(pipe, dir)
	if err != nil {
		// Do not turn a real build exit into a cancellation on an empty stream.
		pipe.Close()
	}
	waitErr := cmd.Wait()
	if err != nil || waitErr != nil {
		// Cancelling the Docker client need not stop the container.
		err = errors.Join(err, removeDeliveryCID(cid))
		return nil, errors.Join(err, waitErr, ctx.Err())
	}
	s.artifactSHA, err = s.artifactDigest(ctx, task)
	return log.buf.Bytes(), err
}

func removeDeliveryCID(cid string) error {
	b, err := os.ReadFile(cid)
	if os.IsNotExist(err) {
		return nil
	}
	id := strings.TrimSpace(string(b))
	if err != nil || !containerDigest.MatchString(id) {
		return errors.New("无法核实待清理的验收容器")
	}
	return (&testedService{id: id}).remove()
}

func unpackDeliveryBuild(src io.Reader, dir string) error {
	// Reject aliases, duplicate members and links before materializing anything
	// at that path. The new destination is private and never mounted writable.
	stream := &io.LimitedReader{R: src, N: maxDeliveryBuild + 16<<20}
	tr := tar.NewReader(stream)
	var total int64
	seen := map[string]bool{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir && h.Name == "./" {
			continue
		}
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		}
		if !fs.ValidPath(name) || strings.Contains(name, "/.") || name == "dist/index.html" && h.Typeflag != tar.TypeReg || strings.Contains(name, "\\") || seen[name] || len(seen) >= 8192 ||
			!(name == "app.jar" && h.Typeflag == tar.TypeReg || name == "dist" && h.Typeflag == tar.TypeDir || strings.HasPrefix(name, "dist/")) {
			return errors.New("构建产物路径无效、重复或超限")
		}
		seen[name] = true
		if h.Typeflag == tar.TypeDir {
			continue
		}
		total += h.Size
		if h.Typeflag != tar.TypeReg || h.Linkname != "" || total > maxDeliveryBuild {
			return errors.New("构建产物类型或大小无效")
		}
		path := filepath.Join(dir, name)
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0400)
		if err != nil {
			return err
		}
		_, err = io.CopyN(dst, tr, h.Size)
		if err = errors.Join(err, dst.Close()); err != nil {
			return err
		}
	}
	if _, err := io.Copy(io.Discard, stream); err != nil || stream.N == 0 || !seen["app.jar"] || !seen["dist/index.html"] {
		return errors.New("构建产物不完整或超限")
	}
	return nil
}

// Bind the exact set of paths and their bytes to this build. No digest or
// source directory supplied by the application is trusted on restart or 05.
func (s *testedService) artifactDigest(ctx context.Context, task string) (string, error) {
	dir := filepath.Join(s.dir, "out")
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	if err := enc.Encode([]string{task, s.scope.Commit, s.image, s.browser}); err != nil {
		return "", err
	}
	var size int64
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return enc.Encode(rel + "/")
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		size += info.Size()
		if !info.Mode().IsRegular() || !ok || st.Nlink != 1 || size > maxDeliveryBuild || (rel == "dist/index.html" && info.Size() == 0) {
			return errors.New("构建产物不是有效的独立文件")
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		if rel == "app.jar" {
			jar, err := zip.NewReader(f, info.Size())
			if err != nil {
				return errors.New("JAR 格式无效")
			}
			if err := checkJarEntry(jar); err != nil {
				return err
			}
		}
		sum := sha256.New()
		if _, err = io.CopyN(sum, f, info.Size()); err != nil {
			return err
		}
		return enc.Encode([]string{rel, fmt.Sprintf("%x", sum.Sum(nil))})
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func (s *testedService) checkArtifacts(ctx context.Context, task string) error {
	if s.artifactSHA == "" {
		return nil
	}
	digest, err := s.artifactDigest(ctx, task)
	if err != nil {
		return err
	}
	if digest != s.artifactSHA {
		return errors.New("构建产物与本次验收不一致")
	}
	return nil
}

// Read only the main manifest section. A continued header starts with a
// single space. For a Boot JAR the executable is its launcher, not Start-Class.
func checkJarEntry(jar *zip.Reader) error {
	const limit = 64 << 10
	m, err := jar.Open("META-INF/MANIFEST.MF")
	if err != nil {
		return errors.New("JAR 缺少清单")
	}
	defer m.Close()
	raw, err := io.ReadAll(io.LimitReader(m, limit+1))
	if err != nil || len(raw) > limit {
		return errors.New("JAR 清单无效或超限")
	}
	lines := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines = strings.ReplaceAll(lines, "\r", "\n")
	main, _, _ := strings.Cut(lines, "\n\n")
	var entry string
	for _, line := range strings.Split(strings.ReplaceAll(main, "\n ", ""), "\n") {
		key, value, ok := strings.Cut(line, ": ")
		if !ok || !strings.EqualFold(key, "Main-Class") {
			continue
		}
		if entry != "" || strings.TrimSpace(value) == "" || strings.ContainsAny(value, "/\\") {
			return errors.New("JAR 入口无效")
		}
		entry = strings.ReplaceAll(strings.TrimSpace(value), ".", "/") + ".class"
	}
	if entry == "" || !fs.ValidPath(entry) {
		return errors.New("JAR 缺少有效的 Main-Class")
	}
	class, err := jar.Open(entry)
	if err != nil {
		return errors.New("JAR 缺少入口类")
	}
	defer class.Close()
	var header [10]byte
	if _, err = io.ReadFull(class, header[:]); err != nil || !bytes.Equal(header[:4], []byte{0xca, 0xfe, 0xba, 0xbe}) {
		return errors.New("JAR 入口类文件无效")
	}
	return nil
}
