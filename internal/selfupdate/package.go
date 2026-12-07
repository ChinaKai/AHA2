package selfupdate

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxPackage        = 512 << 20
	maxExtracted      = 1536 << 20
	maxArchive        = maxExtracted + 32<<20
	maxArchiveEntries = 20000
	downloadTimeout   = 10 * time.Minute
)

func expectedHash(body []byte, name string) ([]byte, error) {
	var digest []byte
	scanner := bufio.NewScanner(bytes.NewReader(body))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 || strings.TrimPrefix(fields[1], "*") != name {
			continue
		}
		value, err := hex.DecodeString(fields[0])
		if err != nil || len(value) != sha256.Size || len(fields) != 2 || digest != nil {
			return nil, errors.New("SHA256SUMS 中的平台包校验值无效或重复")
		}
		digest = value
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("读取 SHA256SUMS：%w", err)
	}
	if digest == nil {
		return nil, errors.New("SHA256SUMS 缺少当前平台安装包的校验值")
	}
	return digest, nil
}

func (g github) download(ctx context.Context, rel release, a asset, dir string, progress func(int64, int64), verifying func() error) (string, error) {
	sums := rel.asset(checksumName)
	if !g.validAsset(rel.Tag, sums) || !g.validAsset(rel.Tag, a) {
		return "", errors.New("GitHub Release 缺少可信的平台包或 SHA256SUMS")
	}
	client, err := g.requestClient(ctx, downloadTimeout, func(u *url.URL) bool {
		if sameOrigin(u, g.web) {
			return u.Path == repository+"/download/"+rel.Tag+"/"+a.Name ||
				u.Path == repository+"/download/"+rel.Tag+"/"+checksumName
		}
		return g.allowedDownload(u)
	})
	if err != nil {
		return "", err
	}
	defer client.CloseIdleConnections()
	response, err := get(ctx, client, sums.URL, "application/octet-stream")
	if err != nil {
		return "", fmt.Errorf("下载 SHA256SUMS：%w", err)
	}
	body, err := readBounded(response.Body, 1<<20)
	response.Body.Close()
	if err != nil {
		return "", fmt.Errorf("读取 SHA256SUMS：%w", err)
	}
	expected, err := expectedHash(body, a.Name)
	if err != nil {
		return "", err
	}
	if a.Size > maxPackage {
		return "", errors.New("平台安装包超过 512 MiB 上限")
	}
	response, err = get(ctx, client, a.URL, "application/octet-stream")
	if err != nil {
		return "", fmt.Errorf("下载平台安装包：%w", err)
	}
	defer response.Body.Close()
	if response.ContentLength > maxPackage {
		return "", errors.New("平台安装包超过 512 MiB 上限")
	}
	total := a.Size
	if response.ContentLength > 0 {
		total = response.ContentLength
	}
	progress(0, total)

	filename := filepath.Join(dir, a.Name)
	file, err := os.OpenFile(filename+".tmp", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	hasher := sha256.New()
	writer := &downloadWriter{
		ctx: ctx, output: io.MultiWriter(file, hasher), total: total, progress: progress,
		started: time.Now(),
	}
	n, err := io.CopyBuffer(writer, io.LimitReader(response.Body, maxPackage+1), make([]byte, 64<<10))
	if err != nil {
		// A body read after a CDN redirect can also carry a signed URL.
		return "", errors.New("平台安装包下载中断")
	}
	if n > maxPackage {
		return "", errors.New("平台安装包超过 512 MiB 上限")
	}
	if n == 0 || (a.Size > 0 && n != a.Size) {
		return "", errors.New("平台安装包实际大小与 Release 记录不符")
	}
	progress(n, total)
	if err := verifying(); err != nil {
		return "", err
	}
	if !bytes.Equal(hasher.Sum(nil), expected) {
		return "", errors.New("平台安装包 SHA-256 校验失败")
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(file.Name(), filename); err != nil {
		return "", err
	}
	return filename, nil
}

type downloadWriter struct {
	ctx            context.Context
	output         io.Writer
	started        time.Time
	total, written int64
	progress       func(int64, int64)
}

func (w *downloadWriter) Write(p []byte) (int, error) {
	const bytesPerSecond = 32 << 20
	// A small burst lets tiny downloads finish without an artificial delay.
	elapsed := time.Duration(w.written+int64(len(p))-(1<<20)) * time.Second / bytesPerSecond
	if wait := time.Until(w.started.Add(elapsed)); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-w.ctx.Done():
			return 0, w.ctx.Err()
		}
	}
	n, err := w.output.Write(p)
	w.written += int64(n)
	w.progress(w.written, w.total)
	return n, err
}

// Extract only directories and regular files into a private, newly created
// tree. Refuse links, devices, duplicate files, sparse files and path aliases.
func extractPackage(filename, destination, root string) (string, error) {
	src, err := os.Open(filename)
	if err != nil {
		return "", err
	}
	defer src.Close()
	unzipped, err := gzip.NewReader(src)
	if err != nil {
		return "", err
	}
	defer unzipped.Close()
	bounded := &io.LimitedReader{R: unzipped, N: maxArchive + 1}
	reader := tar.NewReader(bounded)
	var size int64
	for count := 0; ; count++ {
		entry, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if count >= maxArchiveEntries {
			return "", errors.New("平台安装包解压条目过多")
		}
		name := strings.TrimSuffix(entry.Name, "/")
		if (name != root && !strings.HasPrefix(name, root+"/")) || path.Clean(name) != name ||
			strings.ContainsAny(name, "\\:\x00") || path.IsAbs(name) {
			return "", fmt.Errorf("平台安装包包含不安全的路径 %q", entry.Name)
		}
		file := filepath.Join(destination, filepath.FromSlash(name))
		switch entry.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(file, 0700)
		case tar.TypeReg:
			if entry.Size < 0 || entry.Size > maxPackage || entry.Size > maxExtracted-size {
				return "", errors.New("平台安装包超过解压大小限制")
			}
			for key := range entry.PAXRecords {
				if strings.HasPrefix(key, "GNU.sparse") {
					return "", errors.New("平台安装包包含稀疏文件")
				}
			}
			size += entry.Size
			err = extractFile(reader, file, 0600|entry.FileInfo().Mode().Perm()&0100)
		default:
			return "", fmt.Errorf("平台安装包包含不支持的条目 %q", name)
		}
		if err != nil {
			return "", err
		}
	}
	// Read through the gzip trailer so that corruption and excessive padding
	// after the end of the tar are also detected.
	if _, err := io.Copy(io.Discard, bounded); err != nil {
		return "", err
	}
	if bounded.N == 0 {
		return "", errors.New("平台安装包超过解压大小限制")
	}
	script := filepath.Join(destination, root, "install.sh")
	info, err := os.Stat(script)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("平台安装包缺少 install.sh")
	}
	return script, nil
}

func extractFile(reader io.Reader, filename string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(filename, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(file, reader)
	return errors.Join(copyErr, file.Close())
}
