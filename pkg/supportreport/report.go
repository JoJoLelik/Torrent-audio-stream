// Package supportreport creates user-controlled diagnostic archives.
//
// Collection is synchronous and happens only when Create is called. The
// package does not upload, schedule, or retain reports anywhere except the
// output directory selected by the caller.
package supportreport

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const publicIPEndpoint = "https://api64.ipify.org"

type Request struct {
	Kind            string `json:"kind"`
	Text            string `json:"text"`
	IncludeMetadata bool   `json:"include_metadata"` // kept for compatibility: metadata is always included
	IncludeLog      bool   `json:"include_log"`
}

type Options struct {
	OutputDir string
	LogPath   string
	DiskPath  string
	Version   string
	Client    *http.Client
	Now       func() time.Time
}

type Result struct {
	Path string `json:"path"`
}

type reportRequest struct {
	CreatedAt time.Time `json:"created_at"`
	Request
}

type Metadata struct {
	CollectedAt time.Time         `json:"collected_at"`
	AppVersion  string            `json:"app_version,omitempty"`
	Username    string            `json:"username,omitempty"`
	Hostname    string            `json:"hostname,omitempty"`
	OS          OSInfo            `json:"os"`
	CPU         CPUInfo           `json:"cpu"`
	Memory      MemoryInfo        `json:"memory"`
	Disk        DiskInfo          `json:"disk"`
	Network     NetworkInfo       `json:"network"`
	Errors      map[string]string `json:"errors,omitempty"`
}

type OSInfo struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Arch    string `json:"arch"`
}

type CPUInfo struct {
	Model        string `json:"model,omitempty"`
	LogicalCores int    `json:"logical_cores"`
}

type MemoryInfo struct {
	TotalBytes uint64 `json:"total_bytes,omitempty"`
}

type DiskInfo struct {
	Path       string `json:"path"`
	TotalBytes uint64 `json:"total_bytes,omitempty"`
	FreeBytes  uint64 `json:"free_bytes,omitempty"`
}

type NetworkInfo struct {
	LocalIPs   []string `json:"local_ips"`
	ExternalIP string   `json:"external_ip,omitempty"`
}

func Create(ctx context.Context, opts Options, req Request) (Result, error) {
	req.Kind = strings.TrimSpace(req.Kind)
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" {
		return Result{}, errors.New("request text is empty")
	}
	if opts.OutputDir == "" {
		return Result{}, errors.New("output directory is empty")
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	at := now()
	if err := os.MkdirAll(opts.OutputDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("make output directory: %w", err)
	}
	name := "support_report_" + at.Format("20060102_150405") + ".zip"
	path := filepath.Join(opts.OutputDir, name)
	tmp, err := os.CreateTemp(opts.OutputDir, ".support_report_*.zip")
	if err != nil {
		return Result{}, fmt.Errorf("create report: %w", err)
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		_ = tmp.Close()
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()

	zw := zip.NewWriter(tmp)
	if err := writeJSON(zw, "request.json", reportRequest{CreatedAt: at, Request: req}); err != nil {
		return Result{}, err
	}
	// Metadata goes into every report; the form says so.
	meta := collectMetadata(ctx, opts, at)
	if err := writeJSON(zw, "metadata.json", meta); err != nil {
		return Result{}, err
	}
	if req.IncludeLog {
		if err := writeFile(zw, "tas.log", opts.LogPath); err != nil {
			return Result{}, err
		}
	}
	if err := zw.Close(); err != nil {
		return Result{}, fmt.Errorf("finish report: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Result{}, fmt.Errorf("close report: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return Result{}, fmt.Errorf("save report: %w", err)
	}
	ok = true
	return Result{Path: path}, nil
}

func collectMetadata(ctx context.Context, opts Options, at time.Time) Metadata {
	m := Metadata{
		CollectedAt: at,
		AppVersion:  opts.Version,
		OS:          OSInfo{Name: runtime.GOOS, Version: osVersion(), Arch: runtime.GOARCH},
		CPU:         CPUInfo{Model: cpuModel(), LogicalCores: runtime.NumCPU()},
		Disk:        DiskInfo{Path: opts.DiskPath},
		Network:     NetworkInfo{LocalIPs: LocalIPs()},
		Errors:      map[string]string{},
	}
	if u, err := user.Current(); err == nil {
		m.Username = u.Username
	} else {
		m.Errors["username"] = err.Error()
	}
	if h, err := os.Hostname(); err == nil {
		m.Hostname = h
	} else {
		m.Errors["hostname"] = err.Error()
	}
	if total, err := totalMemory(); err == nil {
		m.Memory.TotalBytes = total
	} else {
		m.Errors["memory"] = err.Error()
	}
	if total, free, err := diskSpace(opts.DiskPath); err == nil {
		m.Disk.TotalBytes, m.Disk.FreeBytes = total, free
	} else {
		m.Errors["disk"] = err.Error()
	}
	if ip, err := externalIP(ctx, opts.Client); err == nil {
		m.Network.ExternalIP = ip
	} else {
		m.Errors["external_ip"] = err.Error()
	}
	if len(m.Errors) == 0 {
		m.Errors = nil
	}
	return m
}

func externalIP(ctx context.Context, client *http.Client) (string, error) {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, publicIPEndpoint, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ip service returned %s", resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil {
		return "", err
	}
	ip := strings.TrimSpace(string(b))
	if net.ParseIP(ip) == nil {
		return "", errors.New("ip service returned an invalid address")
	}
	return ip, nil
}

func LocalIPs() []string {
	var out []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ip, _, err := net.ParseCIDR(addr.String())
			if err != nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
				continue
			}
			out = append(out, ip.String())
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func writeJSON(zw *zip.Writer, name string, value any) error {
	w, err := zw.Create(name)
	if err != nil {
		return fmt.Errorf("add %s: %w", name, err)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}

func writeFile(zw *zip.Writer, name, source string) error {
	f, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("open %s: %w", name, err)
	}
	defer f.Close()
	w, err := zw.Create(name)
	if err != nil {
		return fmt.Errorf("add %s: %w", name, err)
	}
	if _, err := io.Copy(w, f); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}
