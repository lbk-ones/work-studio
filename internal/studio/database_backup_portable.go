package studio

import (
	"context"
	"crypto/cipher"
	"errors"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	p "work-studio/pkg/agentprotocol"
)

const (
	portableMagic               = "WSPB\x01"
	portableID                  = "portable"
	portableSaltBytes           = 32
	portableLimit         int64 = 16 << 30
	portableExpandedLimit int64 = 64 << 30
	portableBlockLimit          = 4 << 20
	portableFrames              = 1_000_000
)

var (
	invalidPortable     = errors.New("口令错误或便携文件不完整、已损坏或格式不受支持")
	unsupportedPortable = errors.New("结构、字段或数据不符合便携格式的安全限制，请检查表定义和数据范围")
	portableIO          = errors.New("无法读写便携文件，请检查目录权限、磁盘空间及文件类型")
	portableTooLarge    = errors.New("超出便携备份的文件、数据块或记录数量上限")
)

type backupPortable struct {
	path     string
	password []byte
}

func strongPortablePassword(text string) bool {
	if len(text) > 1024 || !utf8.ValidString(text) || strings.TrimSpace(text) != text {
		return false
	}
	n := utf8.RuneCountInString(text)
	if n < 16 || n > 256 {
		return false
	}
	seen := map[rune]bool{}
	groups := map[int]bool{}
	for _, v := range text {
		if !unicode.IsPrint(v) {
			return false
		}
		seen[v] = true
		switch {
		case unicode.IsLower(v):
			groups[0] = true
		case unicode.IsUpper(v):
			groups[1] = true
		case unicode.IsNumber(v):
			groups[2] = true
		case unicode.IsLetter(v):
			groups[3] = true
		case !unicode.IsSpace(v):
			groups[4] = true
		}
	}
	return len(seen) >= 8 && len(groups) >= 3
}

func portableCipher(password, salt []byte) (cipher.AEAD, error) {
	if len(salt) != portableSaltBytes {
		return nil, invalidPortable
	}
	// The format fixes all KDF parameters. Nothing in a file can choose
	// an allocation size, parallelism, algorithm or iteration count.
	key := argon2.IDKey(password, salt, 3, 64*1024, 2, 32)
	defer clear(key)
	return backupCipher(key)
}

func (s *Studio) DatabaseBackupExport(ctx context.Context, archiveID, path, password string) (string, error) {
	if !p.ValidID(archiveID) {
		return "", errors.New("请选择一个可用的备份包")
	}
	return s.startPortable(ctx, DatabaseBackupRequest{Action: "export", ArchiveID: archiveID}, path, password)
}

func (s *Studio) DatabaseBackupImport(ctx context.Context, path, password string) (string, error) {
	return s.startPortable(ctx, DatabaseBackupRequest{Action: "import"}, path, password)
}

func (s *Studio) startPortable(ctx context.Context, req DatabaseBackupRequest, path, password string) (string, error) {
	if !strongPortablePassword(password) {
		return "", errors.New("请使用 16 至 256 个可见字符的独立口令，至少 8 个不同字符，含大小写、数字、其他文字和符号中的至少三类")
	}
	name := filepath.Base(path)
	if !filepath.IsAbs(path) || !filepath.IsLocal(name) || strings.ContainsAny(name, ":\x00\r\n") || !strings.EqualFold(filepath.Ext(name), ".wsbp") {
		return "", errors.New("请选择本机 .wsbp 便携备份文件")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	transfer := &backupPortable{path: path, password: []byte(password)}
	id, err := s.backups.start(ctx, req, nil, transfer)
	if err != nil {
		clear(transfer.password)
	}
	return id, err
}

// Bound structural amplification before JSON decoding. A frame containing
// millions of empty objects can be small on disk but huge in Go structs.
func portableFrameBudget(data []byte) bool {
	if len(data) > portableBlockLimit {
		return false
	}
	var depth, arrays, objects, separators int
	var quoted, escaped bool
	for _, b := range data {
		if quoted {
			if escaped {
				escaped = false
			} else if b == '\\' {
				escaped = true
			} else if b == '"' {
				quoted = false
			}
			continue
		}
		switch b {
		case '"':
			quoted = true
		case '{':
			objects++
			depth++
		case '[':
			arrays++
			depth++
		case '}', ']':
			depth--
		case ',':
			separators++
		default:
			continue
		}
		if depth < 0 || depth > 12 || arrays > 10000 || objects > 20000 || separators > 250000 {
			return false
		}
	}
	return !quoted && depth == 0
}
