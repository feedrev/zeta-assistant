package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"unicode/utf8"
)

func decode(data []byte) (Config, error) {
	if !utf8.Valid(data) {
		return Config{}, fmt.Errorf("%w: JSON is not UTF-8", ErrInvalidConfig)
	}
	if err := uniqueKeys(json.NewDecoder(bytes.NewReader(data))); err != nil {
		return Config{}, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return Config{}, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	versionJSON, ok := fields["version"]
	if !ok {
		return Config{}, fmt.Errorf("%w: missing version", ErrInvalidConfig)
	}
	var version int
	if err := json.Unmarshal(versionJSON, &version); err != nil {
		return Config{}, fmt.Errorf("%w: invalid version: %w", ErrInvalidConfig, err)
	}
	if err := validateVersion(version); err != nil {
		return Config{}, err
	}
	for _, key := range []string{"projects", "hosts", "settings"} {
		if _, ok := fields[key]; !ok {
			return Config{}, fmt.Errorf("%w: missing %s", ErrInvalidConfig, key)
		}
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(fields["settings"], &settings); err != nil {
		return Config{}, fmt.Errorf("%w: settings must be an object", ErrInvalidConfig)
	}
	for _, key := range []string{"username", "currentHostId"} {
		if _, ok := settings[key]; !ok {
			return Config{}, fmt.Errorf("%w: missing settings.%s", ErrInvalidConfig, key)
		}
	}
	var c Config
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return Config{}, fmt.Errorf("%w: expected one JSON document", ErrInvalidConfig)
	}
	return c, validate(c)
}

// encoding/json принимает повторные ключи, что может незаметно заменить настройки.
func uniqueKeys(d *json.Decoder) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	if delimiter == '{' {
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok {
				return fmt.Errorf("expected an object key")
			}
			if seen[name] {
				return fmt.Errorf("duplicate JSON key %q", name)
			}
			seen[name] = true
			if err := uniqueKeys(d); err != nil {
				return err
			}
		}
	} else if delimiter == '[' {
		for d.More() {
			if err := uniqueKeys(d); err != nil {
				return err
			}
		}
	}
	_, err = d.Token()
	return err
}
