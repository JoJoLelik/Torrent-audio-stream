package player

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// registryPaths are the players' executables as Windows knows them: App
// Paths, VLC's own key, and the uninstall entries, whose icon is usually the
// executable or sits next to it.
func registryPaths() []string {
	var out []string
	roots := []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE}
	for _, root := range roots {
		for _, exe := range []string{"foobar2000.exe", "AIMP.exe", "vlc.exe"} {
			if v := readString(root, `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\`+exe, ""); v != "" {
				out = append(out, unquote(v))
			}
		}
	}
	if v := readString(registry.LOCAL_MACHINE, `SOFTWARE\VideoLAN\VLC`, ""); v != "" {
		out = append(out, unquote(v))
	}
	for _, root := range roots {
		for _, base := range []string{
			`SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`,
			`SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`,
		} {
			out = append(out, uninstallPaths(root, base)...)
		}
	}
	return out
}

func uninstallPaths(root registry.Key, base string) []string {
	k, err := registry.OpenKey(root, base, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return nil
	}
	defer k.Close()
	names, err := k.ReadSubKeyNames(-1)
	if err != nil {
		return nil
	}
	var out []string
	for _, n := range names {
		sub := base + `\` + n
		var exe string
		switch name := strings.ToLower(readString(root, sub, "DisplayName")); {
		case strings.HasPrefix(name, "foobar2000"):
			exe = "foobar2000.exe"
		case strings.HasPrefix(name, "aimp"):
			exe = "AIMP.exe"
		case strings.HasPrefix(name, "vlc"):
			exe = "vlc.exe"
		default:
			continue
		}
		if dir := readString(root, sub, "InstallLocation"); dir != "" {
			out = append(out, filepath.Join(unquote(dir), exe))
		}
		if icon := readString(root, sub, "DisplayIcon"); icon != "" {
			// "C:\Program Files\AIMP\Uninstall.exe" or "...\vlc.exe,0".
			icon, _, _ = strings.Cut(unquote(icon), ",")
			out = append(out, filepath.Join(filepath.Dir(unquote(icon)), exe))
		}
	}
	return out
}

func readString(root registry.Key, path, name string) string {
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, err := k.GetStringValue(name)
	if err != nil {
		return ""
	}
	return v
}

func unquote(s string) string { return strings.Trim(strings.TrimSpace(s), `"`) }
