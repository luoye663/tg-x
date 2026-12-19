package transfer

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
)

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

// 仅替换网络 RPC，断点处理、流式下载和写盘都使用生产实现。
type partialRPC struct {
	downloader.Client
	offset int64
}

func (p *partialRPC) UploadGetFile(_ context.Context, r *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
	if r.Offset != p.offset {
		return nil, fmt.Errorf("请求偏移 %d，期望 %d", r.Offset, p.offset)
	}
	return &tg.UploadFile{Type: &tg.StorageFileMp4{}, Bytes: []byte("tail")}, nil
}

func (p *partialRPC) Download(loc tg.InputFileLocationClass) *downloader.Builder {
	return downloader.NewDownloader().Download(p, loc)
}

func (p *partialRPC) API() *tg.Client { return nil }

func TestGotdResumeOverTwoGiB(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	must(t, err)
	defer root.Close()
	const base int64 = 3 << 30
	tmp := "resume.part"
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY, 0600)
	must(t, err)
	_, err = f.WriteAt([]byte("abc??"), base-3)
	must(t, err)
	must(t, f.Close())
	it := Item{Size: base + 4, Ref: &FileRef{ID: 1}}
	must(t, DownloadTelegram(t.Context(), &partialRPC{offset: base}, root, 1, it, tmp))
	f, err = root.Open(tmp)
	must(t, err)
	defer f.Close()
	buf := make([]byte, 7)
	_, err = f.ReadAt(buf, base-3)
	must(t, err)
	if string(buf) != "abctail" {
		t.Fatalf("断点写入异常 %q", buf)
	}
}
