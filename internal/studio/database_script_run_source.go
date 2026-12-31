package studio

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	p "work-studio/pkg/agentprotocol"
)

const (
	largeScriptFileLimit = 8 << 30
	largeScriptBlock     = 256 << 10
	largeScriptPageSize  = 32 << 10
	largeStatementLimit  = 1 << 20
	// Worst-case JSON expansion is 6 bytes per input byte. Keep WSS packets
	// below the normal database message limit, including the envelope.
	largeScriptPacket = 384 << 10
)

var errSQLFileChanged = errors.New("文件已被替换、修改或无法读取，请重新选择并预检")

type LargeScriptFile struct {
	Token string `json:"token"`
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	Pages int    `json:"pages"`
}
type LargeScriptPage struct {
	Page int    `json:"page"`
	Text string `json:"text"`
}

// Only a native picker creates this object. Never deserialize a path from Wails.
type LargeScriptSource struct {
	path     string
	original os.FileInfo
	info     LargeScriptFile
}

func NewLargeScriptSource(path string) (*LargeScriptSource, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if !filepath.IsAbs(path) || (ext != ".sql" && ext != ".txt") || strings.Contains(filepath.Base(path), ":") {
		return nil, errors.New("请选择本机的 .sql 或 .txt 文件")
	}
	stat, err := databaseFileIdentity(path)
	if err != nil || !stat.Mode().IsRegular() {
		return nil, errors.New("请使用可读的普通 SQL 文件")
	}
	if stat.Size() <= 0 || stat.Size() > largeScriptFileLimit {
		return nil, errors.New("脚本应为非空文件，最大支持 8 GiB")
	}
	info := LargeScriptFile{Token: p.ID(), Name: stat.Name(), Bytes: stat.Size(), Pages: int((stat.Size() + largeScriptPageSize - 1) / largeScriptPageSize)}
	return &LargeScriptSource{path: path, original: stat, info: info}, nil
}

func (s *LargeScriptSource) Info() LargeScriptFile { return s.info }
func (s *LargeScriptSource) same(stat os.FileInfo) bool {
	return sameSource(stat, s.original)
}
func (s *LargeScriptSource) open() (*os.File, error) {
	stat, err := os.Lstat(s.path)
	if err != nil || !s.same(stat) {
		return nil, errSQLFileChanged
	}
	f, err := os.Open(s.path)
	if err != nil {
		return nil, errSQLFileChanged
	}
	if stat, err = f.Stat(); err != nil || !s.same(stat) {
		f.Close()
		return nil, errSQLFileChanged
	}
	return f, nil
}

type scriptDigest [sha256.Size]byte

// A fixed-size digest index bounds memory even on very large imports. A full
// verification runs before opening a writer. Each block is then checked again
// before it reaches the lexer, covering in-place edits during execution.
type verifiedScriptReader struct {
	ctx       context.Context
	file      *os.File
	size, pos int64
	hashes    []scriptDigest
	verify    bool
	block     []byte
	unread    []byte
	tick      func(int64)
}

func (r *verifiedScriptReader) Read(dest []byte) (int, error) {
	if len(dest) == 0 {
		return 0, nil
	}
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if len(r.unread) == 0 {
		if r.pos >= r.size {
			return 0, io.EOF
		}
		if r.block == nil {
			r.block = make([]byte, largeScriptBlock)
		}
		buf := r.block[:min(int64(largeScriptBlock), r.size-r.pos)]
		if n, err := r.file.ReadAt(buf, r.pos); n != len(buf) || err != nil {
			return 0, errSQLFileChanged
		}
		check := sha256.Sum256(buf)
		if r.verify {
			index := r.pos / largeScriptBlock
			if index >= int64(len(r.hashes)) || r.hashes[index] != check {
				return 0, errSQLFileChanged
			}
		} else {
			r.hashes = append(r.hashes, check)
		}
		r.unread = buf
		r.pos += int64(len(buf))
		if r.tick != nil {
			r.tick(r.pos)
		}
	}
	n := copy(dest, r.unread)
	r.unread = r.unread[n:]
	return n, nil
}

// Pages include a complete final rune; the next page skips any continuation
// bytes. Concatenating consecutive pages recreates exactly the reviewed text.
func (s *LargeScriptSource) page(ctx context.Context, page int, hashes []scriptDigest) (LargeScriptPage, error) {
	if page < 1 || page > s.info.Pages {
		return LargeScriptPage{}, errors.New("页码超出文件范围")
	}
	f, err := s.open()
	if err != nil {
		return LargeScriptPage{}, err
	}
	defer f.Close()
	start := int64(page-1) * largeScriptPageSize
	origin := start / largeScriptBlock * largeScriptBlock
	reader := &verifiedScriptReader{ctx: ctx, file: f, size: s.info.Bytes, pos: origin, hashes: hashes, verify: len(hashes) > 0}
	if _, err = io.CopyN(io.Discard, reader, start-origin); err != nil {
		return LargeScriptPage{}, err
	}
	buf, err := io.ReadAll(io.LimitReader(reader, largeScriptPageSize+utf8.UTFMax-1))
	if err != nil {
		return LargeScriptPage{}, err
	}
	end := min(largeScriptPageSize, len(buf))
	for end < len(buf) && !utf8.RuneStart(buf[end]) {
		end++
	}
	begin := 0
	if page > 1 {
		for begin < end && begin < utf8.UTFMax-1 && !utf8.RuneStart(buf[begin]) {
			begin++
		}
	}
	text := buf[begin:end]
	if !utf8.Valid(text) {
		return LargeScriptPage{}, fmt.Errorf("第 %d 页不是有效 UTF-8 文本", page)
	}
	return LargeScriptPage{Page: page, Text: string(text)}, nil
}
