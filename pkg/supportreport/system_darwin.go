//go:build darwin

package supportreport

import "golang.org/x/sys/unix"

func totalMemory() (uint64, error) { return unix.SysctlUint64("hw.memsize") }

func diskSpace(path string) (uint64, uint64, error) {
	if path == "" {
		path = "."
	}
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return st.Blocks * uint64(st.Bsize), st.Bavail * uint64(st.Bsize), nil
}

func cpuModel() string  { value, _ := unix.Sysctl("machdep.cpu.brand_string"); return value }
func osVersion() string { value, _ := unix.Sysctl("kern.osproductversion"); return value }
