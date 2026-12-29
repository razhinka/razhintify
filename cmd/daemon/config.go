package main

import "fmt"

// ModuleFlags selects which daemon modules are enabled at startup.
type ModuleFlags struct {
	Subsonic   bool
	API        bool
	GDrive     bool
	LocalDrive bool
	Telegram   bool
	Web        bool
}

var moduleFlagNames = []string{
	"subsonic",
	"api",
	"gdrive",
	"local_drive",
	"telegram",
	"web",
}

// ResolveModules resolves the active module set from parsed flags and visited flag names.
// When none of the module flags are explicitly passed, the default profile is used:
// subsonic, api, gdrive, telegram, and web enabled (local_drive disabled).
// When at least one module flag is passed, only explicitly enabled flags run.
func ResolveModules(raw ModuleFlags, visited map[string]bool) (ModuleFlags, string) {
	anySet := false
	for _, name := range moduleFlagNames {
		if visited[name] {
			anySet = true
			break
		}
	}
	if !anySet {
		return ModuleFlags{
			Subsonic:   true,
			API:        true,
			GDrive:     true,
			LocalDrive: false,
			Telegram:   true,
			Web:        true,
		}, "default"
	}
	return raw, "custom"
}

// EvictionEnabled reports whether LRU eviction of unpinned local cache files is allowed.
// It is enabled only when Google Drive is active and local_drive is not set.
func (m ModuleFlags) EvictionEnabled() bool {
	return m.GDrive && !m.LocalDrive
}

// StorageModeLabel returns a human-readable summary of the active storage policy.
func (m ModuleFlags) StorageModeLabel(maxCacheMB int64) string {
	switch {
	case m.GDrive && m.LocalDrive:
		return "hybrid (local_drive persistent + gdrive sync, LRU eviction disabled)"
	case m.GDrive && !m.LocalDrive:
		if maxCacheMB <= 0 {
			return "gdrive + local cache (eviction disabled)"
		}
		return fmt.Sprintf("gdrive + local LRU cache (%d MiB)", maxCacheMB)
	case !m.GDrive && m.LocalDrive:
		return "local_drive (persistent local disk, LRU eviction disabled)"
	default:
		return "local fallback (no storage flag set; gdrive disabled, LRU eviction disabled)"
	}
}

// FormatSummary formats the active modules banner for startup logging.
func (m ModuleFlags) FormatSummary(profile string) string {
	onOff := func(v bool) string {
		if v {
			return "on"
		}
		return "off"
	}
	return fmt.Sprintf(
		"Modules (%s): subsonic=%s api=%s gdrive=%s local_drive=%s telegram=%s web=%s",
		profile,
		onOff(m.Subsonic),
		onOff(m.API),
		onOff(m.GDrive),
		onOff(m.LocalDrive),
		onOff(m.Telegram),
		onOff(m.Web),
	)
}
