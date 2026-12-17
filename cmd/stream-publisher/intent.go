package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// Intent is the run owner's statement of what may be published. The owner
// replaces the file atomically; the publisher only ever reads it.
type Intent struct {
	SchemaVersion int          `json:"schemaVersion"`
	RunID         string       `json:"runId"`
	Kind          string       `json:"kind"`
	Title         string       `json:"title"`
	StartedAt     time.Time    `json:"startedAt"`
	ExpiresAt     *time.Time   `json:"expiresAt,omitempty"` // nil only for an ongoing public run
	Audience      string       `json:"audience"`
	DelaySeconds  int          `json:"delaySeconds"`
	Views         []IntentView `json:"views"`

	digest string // of the file as read; a changed file is a new session
}

// IntentView allows one director stream, by its roster name, to be shown
// under an approved public id and label.
type IntentView struct {
	Source string `json:"source"`
	ID     string `json:"id"`
	Label  string `json:"label"`
}

const (
	maxIntentBytes = 16 << 10
	maxRunLifetime = 24 * time.Hour
	maxViews       = 10
)

var (
	runIDPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	viewIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	sourcePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{1,31}$`)
	// time.Time checks calendar values but can normalize invalid offsets such as +01:60.
	timestampPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)
	intentKinds      = map[string]bool{"dungeon": true, "pvp": true, "experiment": true}
	audiences        = map[string]bool{"private": true, "public": true}
)

// readRegular reads a small regular file without following a symlink at
// its last component.
func readRegular(path string, limit int64) ([]byte, os.FileInfo, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("not a regular file")
	}
	if info.Size() > limit {
		return nil, nil, fmt.Errorf("%d bytes exceeds the %d byte limit", info.Size(), limit)
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(data)) > limit {
		return nil, nil, fmt.Errorf("grew past the %d byte limit", limit)
	}
	return data, info, nil
}

func plainLine(text string, limit int) bool {
	if text == "" || len(text) > limit || strings.TrimSpace(text) != text {
		return false
	}
	for _, r := range text {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// JSON decoding normally treats null like an omitted pointer and lets a
// repeated field replace an earlier one. Neither is an unambiguous approval.
// Walk the already decoded intent and its views using the decoder's case folding.
func checkIntentFields(d *json.Decoder, field string) error {
	tok, err := d.Token()
	if err != nil {
		return err
	}
	switch value := tok.(type) {
	case nil:
		return errors.New("null is not allowed")
	case string:
		if (strings.EqualFold(field, "startedAt") || strings.EqualFold(field, "expiresAt")) && !timestampPattern.MatchString(value) {
			return errors.New("timestamps must use RFC 3339 with a valid timezone")
		}
	case json.Delim:
		var names []string
		for d.More() {
			var name string
			if value == '{' {
				key, err := d.Token()
				if err != nil {
					return err
				}
				name = key.(string)
				for _, prior := range names {
					if strings.EqualFold(prior, name) {
						return errors.New("duplicate field")
					}
				}
				names = append(names, name)
			}
			if err := checkIntentFields(d, name); err != nil {
				return err
			}
		}
		_, err = d.Token()
	}
	return err
}

// LoadIntent reads and validates the intent. Any failure, including an
// expired intent, means nothing is published.
func LoadIntent(path string, now time.Time) (Intent, error) {
	data, _, err := readRegular(path, maxIntentBytes)
	if err != nil {
		return Intent{}, fmt.Errorf("intent: %w", err)
	}
	var intent Intent
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&intent); err != nil {
		return Intent{}, fmt.Errorf("intent: %w", err)
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return Intent{}, errors.New("intent: trailing data")
	}
	if err := checkIntentFields(json.NewDecoder(bytes.NewReader(data)), ""); err != nil {
		return Intent{}, fmt.Errorf("intent: %w", err)
	}
	sum := sha256.Sum256(data)
	intent.digest = hex.EncodeToString(sum[:])
	return intent, intent.validate(now)
}

func (i Intent) validate(now time.Time) error {
	switch {
	case i.SchemaVersion != 1:
		return errors.New("intent: schemaVersion must be 1")
	case !runIDPattern.MatchString(i.RunID):
		return errors.New("intent: runId must be lower-case letters, digits and hyphens")
	case !intentKinds[i.Kind]:
		return errors.New("intent: kind must be dungeon, pvp or experiment")
	case !plainLine(i.Title, 120):
		return errors.New("intent: title must be one printable line of at most 120 bytes")
	case !audiences[i.Audience]:
		return errors.New("intent: audience must be private or public")
	case i.DelaySeconds < 30 || i.DelaySeconds > 600:
		return errors.New("intent: delaySeconds must be between 30 and 600")
	case i.StartedAt.IsZero():
		return errors.New("intent: startedAt is required")
	case i.StartedAt.After(now.Add(time.Minute)):
		return errors.New("intent: startedAt is in the future")
	case i.ExpiresAt == nil && i.Audience != "public":
		return errors.New("intent: expiresAt is required for private runs")
	case i.ExpiresAt != nil && (i.ExpiresAt.IsZero() || !i.ExpiresAt.After(i.StartedAt) || i.ExpiresAt.Sub(i.StartedAt) > maxRunLifetime):
		return errors.New("intent: expiresAt must be within 24 hours after startedAt")
	case i.ExpiresAt != nil && !now.Before(*i.ExpiresAt):
		return errors.New("intent: expired")
	case len(i.Views) == 0 || len(i.Views) > maxViews:
		return fmt.Errorf("intent: between 1 and %d views are required", maxViews)
	}
	ids, sources := map[string]bool{}, map[string]bool{}
	for _, view := range i.Views {
		switch {
		case !sourcePattern.MatchString(view.Source):
			return fmt.Errorf("intent: view source %q is not a stream name", view.Source)
		case !viewIDPattern.MatchString(view.ID):
			return fmt.Errorf("intent: view id %q must be lower-case letters, digits and hyphens", view.ID)
		case !plainLine(view.Label, 48):
			return fmt.Errorf("intent: view %s label must be one printable line of at most 48 bytes", view.ID)
		case ids[view.ID] || sources[strings.ToLower(view.Source)]:
			return fmt.Errorf("intent: view %s repeats an id or source", view.ID)
		}
		ids[view.ID], sources[strings.ToLower(view.Source)] = true, true
	}
	return nil
}
