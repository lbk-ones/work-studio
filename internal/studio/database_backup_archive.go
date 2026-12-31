package studio

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"time"

	p "work-studio/pkg/agentprotocol"
)

const backupMagic = "WSDB\x01"
const backupFrameLimit = 16 << 20

var invalidBackup = errors.New("备份包校验失败，文件可能损坏、不完整或不属于当前金库")
var backupIO = errors.New("无法读写备份文件，请检查磁盘空间及目录权限")

type backupManifest struct {
	ID, Engine, Scope, Version string
	Tables                     []backupTable
}
type backupTable struct {
	Name, Engine, Options, Collation, Comment string
	AutoIncrement                             uint64
	Columns                                   []backupColumn
	Indexes                                   []backupIndex
	ForeignKeys                               []backupForeign
	Checks                                    []backupCheck
	DDL                                       string
}
type backupColumn struct {
	Name, Type                                            string
	Position                                              int
	Nullable                                              bool
	Default                                               *string
	Extra, Generation, Collation, Comment, Charset, Owner string
	Sequence                                              *backupSequence
}
type backupSequence struct {
	Scope, Name string
	Next        int64
}
type backupIndex struct {
	Name, Kind, Method, Predicate, Comment string
	Parts                                  []backupIndexPart
}
type backupIndexPart struct {
	Column, Expression, Order, Prefix, Options string
}
type backupForeign struct {
	Name, Scope, Table, OnUpdate, OnDelete, Match, Options string
	Columns, References                                    []string
}
type backupCheck struct {
	Name, Clause, Enforced string
}
type backupCount struct {
	Rows int64
	// An order-independent readback check, including duplicates. File
	// authenticity and ordering are enforced separately by the AEAD.
	Totals [4]uint64
}

func (c *backupCount) add(row []*string) int {
	payload, _ := json.Marshal(row)
	digest := sha256.Sum256(payload)
	for i := range c.Totals {
		c.Totals[i] += binary.BigEndian.Uint64(digest[8*i:])
	}
	c.Rows++
	return len(payload)
}

type backupFrame struct {
	Manifest *backupManifest `json:",omitempty"`
	Table    int             `json:",omitempty"`
	Rows     [][]*string     `json:",omitempty"`
	End      []backupCount   `json:",omitempty"`
}
type backupContents struct {
	Manifest *backupManifest
	Counts   []backupCount
	Rows     int64
	SHA256   string
}

func (table *backupTable) writable() int {
	n := 0
	for _, field := range table.Columns {
		if field.Generation == "" {
			n++
		}
	}
	return n
}
func (a *backupContents) accept(frame backupFrame, previous int) error {
	if frame.Table < previous || frame.Table >= len(a.Counts) || len(frame.Rows) == 0 || len(frame.Rows) > 500 || frame.Manifest != nil || frame.End != nil {
		return invalidBackup
	}
	n := a.Manifest.Tables[frame.Table].writable()
	for _, row := range frame.Rows {
		if len(row) != n || n == 0 {
			return invalidBackup
		}
		// Leave enough room for the generated parameterized statement and
		// types. Refuse an archive that the worker could never restore.
		if a.Counts[frame.Table].add(row) > (2<<20)-(256<<10) {
			return errors.New("单行超过恢复参数上限")
		}
		a.Rows++
	}
	return nil
}
func backupCipher(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}
func backupAAD(id string, index int64) []byte {
	return binary.BigEndian.AppendUint64([]byte(backupMagic+id), uint64(index))
}

type backupEncoder struct {
	id         string
	out        io.Writer
	cipher     cipher.AEAD
	index      int64
	size       int64
	compressor *flate.Writer
	buffer     bytes.Buffer
	portable   bool
	expanded   int64
}

func (s *Studio) newBackupEncoder(out io.Writer, manifest *backupManifest) (*backupEncoder, error) {
	key := make([]byte, 32)
	defer clear(key)
	if _, err := rand.Read(key); err != nil {
		return nil, errors.New("无法生成备份密钥")
	}
	protected, err := s.sealSecret("database-backup:"+manifest.ID, key)
	if err != nil || len(protected) > 65536 {
		return nil, errors.New("无法使用本机金库封装备份密钥")
	}
	aead, err := backupCipher(key)
	if err != nil {
		return nil, errors.New("无法初始化加密备份")
	}
	compressor, _ := flate.NewWriter(io.Discard, flate.BestSpeed)
	w := &backupEncoder{id: manifest.ID, out: out, cipher: aead, compressor: compressor}
	if _, err = io.WriteString(out, backupMagic); err != nil {
		return nil, backupIO
	}
	w.size = int64(len(backupMagic))
	if err = w.block(protected); err != nil {
		return nil, err
	}
	if err = w.frame(backupFrame{Manifest: manifest}); err != nil {
		return nil, err
	}
	return w, nil
}
func (w *backupEncoder) block(data []byte) error {
	if w.portable && w.size+4+int64(len(data)) > portableLimit {
		return portableTooLarge
	}
	if err := binary.Write(w.out, binary.BigEndian, uint32(len(data))); err != nil {
		return backupIO
	}
	if n, err := w.out.Write(data); err != nil || n != len(data) {
		return backupIO
	}
	w.size += 4 + int64(len(data))
	return nil
}
func (w *backupEncoder) frame(frame backupFrame) error {
	data, err := json.Marshal(frame)
	if err != nil || len(data) > backupFrameLimit {
		return errors.New("备份结构或单批数据过大，请缩小范围")
	}
	if w.portable {
		w.expanded += int64(len(data))
		if w.index >= portableFrames || w.expanded > portableExpandedLimit || !portableFrameBudget(data) {
			return portableTooLarge
		}
	}
	w.buffer.Reset()
	w.compressor.Reset(&w.buffer)
	if _, err = w.compressor.Write(data); err != nil {
		return backupIO
	}
	if err = w.compressor.Close(); err != nil {
		return backupIO
	}
	packet := w.cipher.Seal(nil, nil, w.buffer.Bytes(), backupAAD(w.id, w.index))
	w.index++
	return w.block(packet)
}
func readBackupBlock(reader io.Reader, limit uint32) ([]byte, error) {
	var n uint32
	if err := binary.Read(reader, binary.BigEndian, &n); err != nil || n == 0 || n > limit {
		return nil, invalidBackup
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(reader, data); err != nil {
		return nil, invalidBackup
	}
	return data, nil
}

func (s *Studio) matchesBackupFile(root *os.Root, r *DatabaseBackupRecord) bool {
	if !r.isArchive() || !p.ValidID(r.ID) || r.Bytes <= 0 {
		return false
	}
	name := r.ID + ".wsbak"
	info, err := root.Lstat(name)
	return err == nil && info.Size() == r.Bytes && s.ownsBackupFile(root, name, r.ID)
}

// Manual deletion, retention and interrupted-task cleanup may only remove an
// envelope owned by this vault and bound to the recorded random id.
func (s *Studio) ownsBackupFile(root *os.Root, name, id string) bool {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := root.Open(name)
	if err != nil {
		return false
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return false
	}
	magic := make([]byte, len(backupMagic))
	if _, err := io.ReadFull(file, magic); err != nil || string(magic) != backupMagic {
		return false
	}
	protected, err := readBackupBlock(file, 65536)
	if err != nil {
		return false
	}
	key, err := s.openSecret("database-backup:"+id, protected)
	defer clear(key)
	return err == nil && len(key) == 32
}

// Decode one bounded, authenticated page at a time. A verified end frame,
// exact table counts and physical EOF are all mandatory. Restore runs this
// once before touching the target, and again inside the data transaction.
func (s *Studio) readBackup(ctx context.Context, reader io.Reader, id string, consume func(backupFrame) error) (backupContents, error) {
	return s.walkBackup(ctx, reader, id, consume, false)
}
func (s *Studio) walkBackup(ctx context.Context, reader io.Reader, id string, consume func(backupFrame) error, headerOnly bool) (backupContents, error) {
	return s.visitBackup(ctx, reader, id, backupVisitor{headerOnly: headerOnly, rows: consume})
}
func (s *Studio) visitBackup(ctx context.Context, reader io.Reader, id string, visit backupVisitor) (backupContents, error) {
	var contents backupContents
	hash := sha256.New()
	reader = io.TeeReader(reader, hash)
	magic := make([]byte, len(backupMagic))
	if _, err := io.ReadFull(reader, magic); err != nil || string(magic) != backupMagic {
		return contents, invalidBackup
	}
	protected, err := readBackupBlock(reader, 65536)
	if err != nil {
		return contents, err
	}
	key, err := s.openSecret("database-backup:"+id, protected)
	defer clear(key)
	if err != nil || len(key) != 32 {
		return contents, invalidBackup
	}
	aead, err := backupCipher(key)
	if err != nil {
		return contents, invalidBackup
	}
	return decodeBackupFrames(ctx, reader, hash, id, aead, visit)
}

type backupVisitor struct {
	headerOnly bool
	portable   bool
	manifest   func(*backupManifest) error
	rows       func(backupFrame) error
}

func decodeBackupFrames(ctx context.Context, reader io.Reader, digest hash.Hash, id string, aead cipher.AEAD, visit backupVisitor) (backupContents, error) {
	var contents backupContents
	manifestID, limit := id, backupFrameLimit
	if visit.portable {
		manifestID, limit = portableID, portableBlockLimit
	}
	var expanded int64
	previous := 0
	for seq := int64(0); ; seq++ {
		if err := ctx.Err(); err != nil {
			return contents, err
		}
		if visit.portable && seq >= portableFrames {
			return contents, portableTooLarge
		}
		packet, err := readBackupBlock(reader, uint32(limit)+(1<<20))
		if err != nil {
			return contents, err
		}
		zipped, err := aead.Open(nil, nil, packet, backupAAD(id, seq))
		if err != nil {
			return contents, invalidBackup
		}
		decompressor := flate.NewReader(bytes.NewReader(zipped))
		data, err := io.ReadAll(io.LimitReader(decompressor, int64(limit)+1))
		closeErr := decompressor.Close()
		if err != nil || closeErr != nil || len(data) > limit {
			return contents, invalidBackup
		}
		if visit.portable {
			expanded += int64(len(data))
			if expanded > portableExpandedLimit || !portableFrameBudget(data) {
				return contents, portableTooLarge
			}
		}
		var frame backupFrame
		if json.Unmarshal(data, &frame) != nil {
			return contents, invalidBackup
		}
		if visit.portable {
			// Require the exact v1 canonical form. Reject duplicate keys,
			// invalid UTF-8, unexpected fields and ambiguous representations.
			encoded, err := json.Marshal(frame)
			if err != nil || !bytes.Equal(encoded, data) {
				return contents, invalidBackup
			}
		}
		switch {
		case seq == 0:
			manifest := frame.Manifest
			if manifest == nil || manifest.ID != manifestID || frame.Table != 0 || !validBackupName(manifest.Scope) || len(manifest.Tables) == 0 || len(manifest.Tables) > backupTableLimit ||
				manifest.Engine != "mysql" && manifest.Engine != "postgresql" || frame.Rows != nil || frame.End != nil {
				return contents, invalidBackup
			}
			contents.Manifest = manifest
			if visit.manifest != nil {
				if err := visit.manifest(manifest); err != nil {
					return contents, err
				}
			}
			if visit.headerOnly {
				return contents, nil
			}
			contents.Counts = make([]backupCount, len(manifest.Tables))
		case frame.End != nil:
			if frame.Table != 0 || frame.Rows != nil || frame.Manifest != nil || len(frame.End) != len(contents.Counts) {
				return contents, invalidBackup
			}
			for i, entry := range frame.End {
				if entry != contents.Counts[i] {
					return contents, invalidBackup
				}
			}
			var trailing [1]byte
			if n, err := reader.Read(trailing[:]); n != 0 || err != io.EOF {
				return contents, invalidBackup
			}
			contents.SHA256 = hex.EncodeToString(digest.Sum(nil))
			return contents, nil
		default:
			if err := contents.accept(frame, previous); err != nil {
				return contents, err
			}
			previous = frame.Table
			if visit.rows != nil {
				if err := visit.rows(frame); err != nil {
					return contents, err
				}
			}
		}
	}
}
func (info backupContents) matches(rec DatabaseBackupRecord) error {
	if info.Manifest == nil || info.Manifest.Engine != rec.Engine || info.Manifest.Scope != rec.Scope ||
		info.Rows != rec.Rows || len(info.Counts) != rec.Total || info.SHA256 != rec.SHA256 {
		return invalidBackup
	}
	return nil
}
func (t *backupTask) execute() error {
	if t.portable != nil {
		return t.transferPortable()
	}
	if t.request.Action == "backup" {
		return t.backup()
	}
	root, err := t.manager.studio.backupRoot(false)
	if err != nil {
		return backupIO
	}
	defer root.Close()
	name := t.archive.ID + ".wsbak"
	stat, err := root.Lstat(name)
	if err != nil || !stat.Mode().IsRegular() || stat.Size() != t.archive.Bytes {
		return invalidBackup
	}
	file, err := root.Open(name)
	if err != nil {
		return backupIO
	}
	defer file.Close()
	t.record.Total = t.archive.Total
	t.phase("校验加密包")
	info, err := t.manager.studio.readBackup(t.ctx, file, t.archive.ID, func(frame backupFrame) error {
		t.record.Rows += int64(len(frame.Rows))
		t.record.Tables = frame.Table + 1
		if time.Since(t.lastReport) >= 250*time.Millisecond {
			t.record.Bytes, _ = file.Seek(0, io.SeekCurrent)
		}
		t.report(false)
		return nil
	})
	if err != nil {
		return err
	}
	if err = info.matches(t.archive); err != nil {
		return err
	}
	t.record.Bytes, t.record.SHA256, t.record.Tables = t.archive.Bytes, info.SHA256, len(info.Counts)
	if t.request.Action == "verify" {
		t.record.Message = fmt.Sprintf("认证、完整性及 %d 行数据校验通过", info.Rows)
		return nil
	}
	return t.restore(file, info)
}
