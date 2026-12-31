package studio

import (
	"compress/flate"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
)

type portableEnvelope struct {
	header string
	cipher cipher.AEAD
}

func newPortableEnvelope(input io.Reader, password []byte) (portableEnvelope, error) {
	var env portableEnvelope
	var salt [portableSaltBytes]byte
	if input != nil {
		var magic [len(portableMagic)]byte
		if _, err := io.ReadFull(input, magic[:]); err != nil || string(magic[:]) != portableMagic {
			return env, invalidPortable
		}
		if _, err := io.ReadFull(input, salt[:]); err != nil {
			return env, invalidPortable
		}
	} else if _, err := rand.Read(salt[:]); err != nil {
		return env, portableIO
	}
	env.header = portableMagic + string(salt[:])
	aead, err := portableCipher(password, salt[:])
	if err != nil {
		return env, invalidPortable
	}
	env.cipher = aead
	return env, nil
}
func (e portableEnvelope) encoder(out io.Writer, manifest *backupManifest) (*backupEncoder, error) {
	compressor, _ := flate.NewWriter(io.Discard, flate.BestSpeed)
	w := &backupEncoder{id: e.header, cipher: e.cipher, compressor: compressor, out: out, portable: true}
	n, err := io.WriteString(out, e.header)
	if err != nil || n != len(e.header) {
		return nil, portableIO
	}
	w.size = int64(n)
	if err = w.frame(backupFrame{Manifest: manifest}); err != nil {
		return nil, err
	}
	return w, nil
}
func (e portableEnvelope) decode(ctx context.Context, file *os.File, visit backupVisitor) (backupContents, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return backupContents{}, portableIO
	}
	h := sha256.New()
	r := io.TeeReader(io.LimitReader(file, portableLimit+1), h)
	header := make([]byte, len(e.header))
	if _, err := io.ReadFull(r, header); err != nil || string(header) != e.header {
		return backupContents{}, invalidPortable
	}
	visit.portable = true
	content, err := decodeBackupFrames(ctx, r, h, e.header, e.cipher, visit)
	if errors.Is(err, invalidBackup) {
		return content, invalidPortable
	}
	return content, err
}

type backupOutput struct {
	root       *os.Root
	file       *os.File
	info       os.FileInfo
	name, part string
}

func createBackupOutput(root *os.Root, name, part string) (*backupOutput, error) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name || !filepath.IsLocal(part) || filepath.Base(part) != part || name == part {
		return nil, backupIO
	}
	if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("无法创建新文件，备份不会覆盖已有文件，请换用新文件名")
	}
	file, err := root.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return nil, backupIO
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, backupIO
	}
	return &backupOutput{root: root, file: file, name: name, part: part, info: info}, nil
}
func (o *backupOutput) matches() bool {
	info, err := o.root.Lstat(o.part)
	return err == nil && info.Mode().IsRegular() && os.SameFile(o.info, info)
}
func (o *backupOutput) close() {
	if o.file != nil {
		_ = o.file.Close()
	}
	if o.matches() {
		_ = o.root.Remove(o.part)
	}
}
func (o *backupOutput) publish(ctx context.Context) error {
	if err := o.file.Close(); err != nil {
		return backupIO
	}
	o.file = nil
	if !o.matches() {
		return backupIO
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The completed file becomes visible in one operation. Never replace a
	// destination that appeared while the user was waiting for validation.
	if err := o.publishExclusive(); err != nil {
		return errors.New("无法安全发布新文件，请确认目标不存在且目录支持无覆盖更名或硬链接")
	}
	return nil
}

func (t *backupTask) transferPortable() error {
	transfer := t.portable
	defer clear(transfer.password)
	importing := t.request.Action == "import"
	studio := t.manager.studio
	if err := t.ctx.Err(); err != nil {
		return err
	}
	workspace, err := studio.backupRoot(importing)
	if err != nil {
		return backupIO
	}
	defer workspace.Close()
	external, err := os.OpenRoot(filepath.Dir(transfer.path))
	if err != nil {
		return portableIO
	}
	defer external.Close()
	source, dest := workspace, external
	input, output := t.archive.ID+".wsbak", filepath.Base(transfer.path)
	localID := ""
	if importing {
		source, dest = external, workspace
		input, output = output, t.record.ID+".wsbak"
		localID = t.record.ID
	}
	info, err := source.Lstat(input)
	if err != nil || !info.Mode().IsRegular() {
		return portableIO
	}
	if info.Size() > portableLimit {
		return portableTooLarge
	}
	if !importing && info.Size() != t.archive.Bytes {
		return invalidBackup
	}
	file, err := source.Open(input)
	if err != nil {
		return portableIO
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Size() != info.Size() {
		return portableIO
	}

	t.phase("派生独立口令密钥")
	var header io.Reader
	if importing {
		header = file
	}
	envelope, err := newPortableEnvelope(header, transfer.password)
	clear(transfer.password)
	transfer.password = nil
	if err != nil {
		return err
	}
	if err = t.ctx.Err(); err != nil {
		return err
	}
	out, err := createBackupOutput(dest, output, t.record.ID+".part")
	if err != nil {
		return err
	}
	defer out.close()

	var schema portableCatalog
	var encoder *backupEncoder
	visit := backupVisitor{
		manifest: func(manifest *backupManifest) error {
			var e error
			schema, e = portableSchema(manifest, localID)
			if e != nil {
				return e
			}
			t.record.Total = len(schema.manifest.Tables)
			if importing {
				t.phase("校验便携数据并写入本机金库")
				encoder, e = studio.newBackupEncoder(out.file, schema.manifest)
			} else {
				t.phase("校验源包并加密便携数据")
				encoder, e = envelope.encoder(out.file, schema.manifest)
			}
			return e
		},
		rows: func(frame backupFrame) error {
			if err := schema.validateRows(frame); err != nil {
				return err
			}
			if err := encoder.frame(frame); err != nil {
				return err
			}
			t.record.Rows += int64(len(frame.Rows))
			if t.record.Rows > 100_000_000 || encoder.size > portableLimit {
				return portableTooLarge
			}
			t.record.Tables = frame.Table + 1
			t.record.Bytes = encoder.size
			t.report(false)
			return t.ctx.Err()
		},
	}
	var verified backupContents
	if importing {
		verified, err = envelope.decode(t.ctx, file, visit)
	} else {
		verified, err = studio.visitBackup(t.ctx, io.LimitReader(file, info.Size()+1), t.archive.ID, visit)
		if err == nil {
			err = verified.matches(t.archive)
		}
	}
	if err != nil {
		return err
	}
	if err = t.ctx.Err(); err != nil {
		return err
	}
	if err = encoder.frame(backupFrame{End: verified.Counts}); err != nil {
		return err
	}
	if encoder.size > portableLimit {
		return portableTooLarge
	}
	t.record.Tables, t.record.Bytes = len(verified.Counts), encoder.size
	t.phase("重新读取并验证加密输出")
	if err = out.file.Sync(); err != nil {
		return portableIO
	}
	if _, err = out.file.Seek(0, io.SeekStart); err != nil {
		return portableIO
	}
	var checked backupContents
	if importing {
		checked, err = studio.readBackup(t.ctx, out.file, localID, nil)
	} else {
		checked, err = envelope.decode(t.ctx, out.file, backupVisitor{})
	}
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(checked.Manifest, schema.manifest) || !slices.Equal(verified.Counts, checked.Counts) || verified.Rows != checked.Rows {
		return invalidPortable
	}
	if importing {
		t.record.Scope, t.record.Engine = checked.Manifest.Scope, checked.Manifest.Engine
		if err = t.checkpointArchive(checked); err != nil {
			return err
		}
	}
	if err = out.publish(t.ctx); err != nil {
		return err
	}
	t.record.SHA256 = checked.SHA256
	if importing {
		t.record.Message = "已校验并存入本机金库。未执行 SQL，只能恢复到已有同构空表"
	} else {
		t.record.Message = "已导出并回读验证便携备份，请将独立口令另行妥善保管"
	}
	return nil
}
