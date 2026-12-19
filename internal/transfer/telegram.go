package transfer

import (
	"context"
	"fmt"
	"io"
	"mime"
	"os"
	"slices"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"

	"tg-x/internal/fileutil"
)

type FileRef struct {
	ID, Hash int64
	Bytes    []byte
	Thumb    string
}

func (f FileRef) location() tg.InputFileLocationClass {
	if f.Thumb != "" {
		return &tg.InputPhotoFileLocation{ID: f.ID, AccessHash: f.Hash, FileReference: f.Bytes, ThumbSize: f.Thumb}
	}
	return &tg.InputDocumentFileLocation{ID: f.ID, AccessHash: f.Hash, FileReference: f.Bytes}
}

func Attachment(m *tg.Message) (Item, bool) {
	it := Item{Message: int64(m.ID), Caption: m.Message}
	switch media := m.Media.(type) {
	case *tg.MessageMediaDocument:
		doc, ok := media.Document.(*tg.Document)
		if !ok {
			return it, false
		}
		it.Ref = &FileRef{ID: doc.ID, Hash: doc.AccessHash, Bytes: doc.FileReference}
		it.Key = fmt.Sprintf("doc:%d", doc.ID)
		it.Size = doc.Size
		for _, attr := range doc.Attributes {
			if name, ok := attr.(*tg.DocumentAttributeFilename); ok {
				it.Original = name.FileName
				it.Name = fileutil.Filename(name.FileName)
				break
			}
		}
		if it.Name == "" {
			ext := ".bin"
			if all, _ := mime.ExtensionsByType(doc.MimeType); len(all) > 0 {
				ext = all[0]
			}
			if doc.MimeType == "video/mp4" {
				ext = ".mp4"
			}
			it.Generated = true
			it.Name = fmt.Sprintf("telegram_%d%s", doc.ID, ext)
		}
	case *tg.MessageMediaPhoto:
		photo, ok := media.Photo.(*tg.Photo)
		if !ok {
			return it, false
		}
		// 渐进式照片最后一层才是完整文件，内嵌小图和占位轮廓不能作为下载目标。
		var thumb string
		for _, s := range photo.Sizes {
			var n int
			var typ string
			switch v := s.(type) {
			case *tg.PhotoSize:
				n = v.Size
				typ = v.Type
			case *tg.PhotoSizeProgressive:
				if len(v.Sizes) > 0 {
					n = slices.Max(v.Sizes)
					typ = v.Type
				}
			}
			if int64(n) > it.Size {
				it.Size = int64(n)
				thumb = typ
			}
		}
		if thumb == "" {
			return it, false
		}
		it.Ref = &FileRef{ID: photo.ID, Hash: photo.AccessHash, Bytes: photo.FileReference, Thumb: thumb}
		it.Generated = true
		it.Name = fmt.Sprintf("photo_%d.jpg", photo.ID)
		it.Key = fmt.Sprintf("photo:%d", photo.ID)
	default:
		return it, false
	}
	return it, true
}

const BlockSize = 512 << 10

func refresh(ctx context.Context, client *tg.Client, user int64, it Item) (tg.InputFileLocationClass, error) {
	response, e := client.MessagesGetMessages(ctx, []tg.InputMessageClass{&tg.InputMessageID{ID: int(it.Message)}})
	if e != nil {
		return nil, e
	}
	if group, ok := response.AsModified(); ok {
		for _, m := range group.GetMessages() {
			msg, ok := m.(*tg.Message)
			if !ok || msg.ID != int(it.Message) {
				continue
			}
			peer, ok := msg.PeerID.(*tg.PeerUser)
			if !ok || peer.UserID != user {
				continue
			}
			if fresh, ok := Attachment(msg); ok && fresh.Key == it.Key && fresh.Size == it.Size {
				return fresh.Ref.location(), nil
			}
		}
	}
	return nil, fmt.Errorf("%w，原消息已失效或附件已变更，请重新发送", ErrPermanent)
}

type telegramDownloader interface {
	Download(tg.InputFileLocationClass) *downloader.Builder
	API() *tg.Client
}

// 顺序写入保证部分文件只含连续数据。断电后从最后一个完整分块恢复。
func DownloadTelegram(ctx context.Context, c telegramDownloader, root *os.Root, user int64, it Item, tmp string) error {
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	offset := st.Size() / BlockSize * BlockSize
	if offset >= it.Size {
		offset = 0
	}
	if err = f.Truncate(offset); err != nil {
		return err
	}
	if _, err = f.Seek(offset, 0); err != nil {
		return err
	}
	if err = StreamTelegram(ctx, c, user, it, offset, f); err != nil {
		return err
	}
	return f.Sync()
}

func StreamTelegram(ctx context.Context, c telegramDownloader, user int64, it Item, offset int64, out io.Writer) error {
	var loc tg.InputFileLocationClass
	if it.Ref != nil {
		loc = it.Ref.location()
	} else {
		var err error
		loc, err = refresh(ctx, c.API(), user, it)
		if err != nil {
			return err
		}
	}
	_, err := c.Download(loc).WithSize(it.Size).WithOffset(offset).WithRefresh(func(ctx context.Context) (tg.InputFileLocationClass, error) { return refresh(ctx, c.API(), user, it) }).Stream(ctx, out)
	return err
}
