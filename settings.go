package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Settings are what the user chose. MOS keeps the file on the boot stick; it is
// written only when a choice changes.
type Settings struct {
	Folder   string   `json:"folder"`   // where the history is saved; "" keeps it in memory only
	Interval int      `json:"interval"` // minutes between saves
	Card     []string `json:"card"`     // readings on the dashboard card; none means a default choice
	Anyway   bool     `json:"anyway"`   // save even if a disk may be asleep
}

const (
	defaultInterval = 60
	minInterval     = 5
	maxInterval     = 1440
	maxCard         = 4
)

// Characters a folder name may have. MOS refuses more in arguments, and a
// narrow set keeps the path readable in messages.
var folderName = regexp.MustCompile(`^[A-Za-z0-9 _.@+-]+$`)

// checkFolder is the form of a folder: inside a pool under /mnt, not its root.
func checkFolder(dir string) error {
	if dir == "" {
		return nil
	}
	rest, ok := strings.CutPrefix(dir, mntDir+"/")
	if !ok || filepath.Clean(dir) != dir || len(dir) > 300 {
		return fmt.Errorf("the folder must be inside a pool, ex. /mnt/cache/history, not %q", dir)
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 2 {
		return fmt.Errorf("choose a folder inside the pool, ex. %s/history", dir)
	}
	for _, p := range parts {
		if p == ".." || p == "." || !folderName.MatchString(p) {
			return fmt.Errorf("the folder name %q has characters that are not taken: use letters, digits, space and _ . @ + -", p)
		}
	}
	return nil
}

func (s *Settings) check() error {
	if err := checkFolder(s.Folder); err != nil {
		return err
	}
	if s.Interval < minInterval || s.Interval > maxInterval {
		return fmt.Errorf("the interval must be from %d to %d minutes", minInterval, maxInterval)
	}
	if len(s.Card) > maxCard {
		return fmt.Errorf("the card holds at most %d readings", maxCard)
	}
	for _, id := range s.Card {
		if id == "" || len(id) > 200 {
			return errors.New("the card names a reading that cannot exist")
		}
	}
	return nil
}

func defaults() Settings { return Settings{Interval: defaultInterval, Card: []string{}} }

// loadSettings gives the defaults for a missing file, and for a damaged or
// wrong one the defaults with the reason: nothing is then written to any pool.
func loadSettings() (Settings, error) {
	s := defaults()
	b, err := os.ReadFile(settingsFile())
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return defaults(), fmt.Errorf("the settings file is damaged, the defaults are used: %w", err)
	}
	if s.Interval == 0 {
		s.Interval = defaultInterval
	}
	if s.Card == nil {
		s.Card = []string{}
	}
	if err := s.check(); err != nil {
		return defaults(), fmt.Errorf("the settings are not usable, the defaults are used: %w", err)
	}
	return s, nil
}

// saveSettings writes the file only if it would change: the stick is flash.
func saveSettings(s Settings) error {
	if err := s.check(); err != nil {
		return err
	}
	if old, err := loadSettings(); err == nil && old.Folder == s.Folder && old.Interval == s.Interval &&
		old.Anyway == s.Anyway && slices.Equal(old.Card, s.Card) {
		return nil
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := settingsFile() + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	// On the disk before it takes the old one's place.
	_, werr := f.Write(append(b, '\n'))
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, settingsFile())
}
