package core

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

func PathsOverlap(a, b string) bool {
	within := func(root, path string) bool {
		rel, err := filepath.Rel(root, path)
		return err == nil && (rel == "." || filepath.IsLocal(rel))
	}
	return within(a, b) || within(b, a)
}

func PortableSaveDirectory(path, data string) (string, error) {
	if !filepath.IsAbs(path) || strings.TrimSpace(path) != path {
		return "", errors.New("请选择平板上的存档文件夹")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("无法打开存档目录：%w", err)
	}
	data, err = filepath.EvalSymlinks(data)
	if err != nil {
		return "", err
	}
	home, _ := os.UserHomeDir()
	home, _ = filepath.EvalSymlinks(home)
	if filepath.Dir(real) == real || PathsOverlap(real, data) || (home != "" && real == home) {
		return "", errors.New("请选择游戏专用的存档子目录，不能同步主目录或 GameSync 数据目录")
	}
	switch strings.ToLower(filepath.Base(real)) {
	case "steam", "steamapps", "compatdata", "drive_c", "pfx", "steamuser", "userdata", "appdata":
		return "", errors.New("目录范围太大，请继续进入该游戏实际存放存档的子目录")
	}
	err = filepath.WalkDir(real, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == real && !d.IsDir() {
			return errors.New("所选路径不是文件夹")
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("目录中包含链接或特殊文件，请选择更具体的存档目录：%s", p)
		}
		return nil
	})
	return real, err
}

// Windows names are case-insensitive. Refuse ambiguous files before a tablet
// upload could make the same manifest impossible to restore on the PC.
func CheckPortablePaths(local, remote SyncManifest) error {
	names := map[string]string{}
	for _, m := range []SyncManifest{local, remote} {
		seen := map[string]bool{}
		for _, file := range m.Files {
			if !fs.ValidPath(file.Path) || file.Path == "." || seen[file.Path] || file.Size < 0 || strings.TrimSpace(file.Path) != file.Path {
				return fmt.Errorf("存档路径无效或重复：%s", file.Path)
			}
			seen[file.Path] = true
			if hash, err := hex.DecodeString(file.SHA256); err != nil || len(hash) != sha256.Size {
				return fmt.Errorf("存档校验值无效：%s", file.Path)
			}
			var prefix string
			parts := strings.Split(file.Path, "/")
			for i, name := range parts {
				base, _, _ := strings.Cut(strings.ToUpper(name), ".")
				base = strings.TrimRight(base, " ")
				if strings.ContainsAny(name, "\\:<>\"|?*") || strings.IndexFunc(name, func(r rune) bool { return r < 32 }) >= 0 ||
					strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") || base == "NUL" || base == "AUX" || base == "CON" || base == "PRN" ||
					(len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9') {
					return fmt.Errorf("Windows 无法使用此文件名：%s", file.Path)
				}
				prefix += name
				key := strings.ToUpper(prefix)
				if i < len(parts)-1 {
					prefix += "/"
				}
				if other, ok := names[key]; ok && other != prefix {
					return fmt.Errorf("文件名大小写或目录冲突，请在同步前处理：%s 和 %s", other, prefix)
				}
				names[key] = prefix
			}
		}
	}
	return nil
}
