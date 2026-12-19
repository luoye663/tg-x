package transfer

import "errors"

type Item struct {
	RemoteTemp             string `json:",omitempty"`
	Modified               int64  `json:",omitempty"`
	Original, Caption      string
	Generated              bool
	Status                 string
	Bytes                  int64
	Name, Key, Path, Error string
	Pending                string `json:",omitempty"`
	Message, Size          int64
	Skipped                bool
	Ref                    *FileRef `json:",omitempty"`
}

var ErrPermanent = errors.New("无法下载")
