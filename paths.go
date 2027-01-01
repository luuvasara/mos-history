package main

import "path/filepath"

// Where the program reads and writes. Variables so that tests can use a made-up tree.
var (
	procDir      = "/proc"
	sysDir       = "/sys"
	devDir       = "/dev"
	bootDir      = "/boot"
	mntDir       = "/mnt"
	branchDir    = "/var/mergerfs"
	runDir       = "/run/mos-history"
	externalFile = "/var/mos/external-sensors.json"
)

func boot(p ...string) string  { return filepath.Join(append([]string{bootDir}, p...)...) }
func settingsFile() string     { return boot("optional", "plugins", "history", "settings.json") }
func nutFile() string          { return boot("config", "system", "nut.json") }
func sensorsFile() string      { return boot("config", "system", "sensors.json") }
func poolsFile() string        { return boot("config", "pools.json") }
func socketFile() string       { return filepath.Join(runDir, "sock") }
func pidFile() string          { return filepath.Join(runDir, "pid") }
func logFile() string          { return filepath.Join(runDir, "log") }
func savedFile() string        { return filepath.Join(runDir, "saved") }
func proc(p ...string) string  { return filepath.Join(append([]string{procDir}, p...)...) }
func sysfs(p ...string) string { return filepath.Join(append([]string{sysDir}, p...)...) }
