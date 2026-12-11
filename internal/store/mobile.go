package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type MobileSettings struct {
	Enabled           bool    `json:"enabled"`
	PushURL           *string `json:"pushUrl"`
	RemoteAccessOptIn bool    `json:"-"`
}

type MobileDevice struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Platform         string `json:"platform"`
	PublicKey        string `json:"-"`
	Access           string `json:"access"`
	PairedAt         int64  `json:"pairedAt"`
	LastSeenAt       *int64 `json:"lastSeenAt"`
	FeishuAccountKey string `json:"-"`
}

func (s *Store) MobileSettings(ctx context.Context) (MobileSettings, error) {
	var settings MobileSettings
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT data FROM mobile_settings WHERE id = 1`).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) == nil {
		_ = json.Unmarshal(fields["enabled"], &settings.Enabled)
		_ = json.Unmarshal(fields["remoteAccessOptIn"], &settings.RemoteAccessOptIn)
		_ = json.Unmarshal(fields["pushUrl"], &settings.PushURL)
	}
	return settings, nil
}

func (s *Store) SaveMobileSettings(ctx context.Context, settings MobileSettings) error {
	data, err := json.Marshal(struct {
		MobileSettings
		RemoteAccessOptIn bool `json:"remoteAccessOptIn"`
	}{settings, settings.RemoteAccessOptIn})
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO mobile_settings (id, data) VALUES (1, ?) ON CONFLICT (id) DO UPDATE SET data = excluded.data`, data)
	return err
}

const mobileDeviceColumns = `id, name, platform, public_key, access, paired_at, last_seen_at, feishu_account_key`

func scanMobileDevice(row interface{ Scan(...any) error }) (MobileDevice, error) {
	var device MobileDevice
	err := row.Scan(&device.ID, &device.Name, &device.Platform, &device.PublicKey, &device.Access, &device.PairedAt, &device.LastSeenAt,
		&device.FeishuAccountKey)
	if device.Access != "operate" {
		device.Access = "view"
	}
	switch device.Platform {
	case "android", "ios", "web", "other":
	default:
		device.Platform = "other"
	}
	return device, err
}

func (s *Store) MobileDevices(ctx context.Context) ([]MobileDevice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+mobileDeviceColumns+` FROM mobile_devices ORDER BY paired_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	devices := []MobileDevice{}
	for rows.Next() {
		device, err := scanMobileDevice(rows)
		if err != nil {
			return nil, err
		}
		devices = append(devices, device)
	}
	return devices, rows.Err()
}

func (s *Store) MobileDevice(ctx context.Context, id string) (MobileDevice, error) {
	return scanMobileDevice(s.db.QueryRowContext(ctx, `SELECT `+mobileDeviceColumns+` FROM mobile_devices WHERE id = ?`, id))
}

func (s *Store) SaveMobileDevice(ctx context.Context, device MobileDevice) error {
	result, err := s.db.ExecContext(ctx, `INSERT INTO mobile_devices (`+mobileDeviceColumns+`) VALUES (?, ?, ?, ?, ?, ?, NULL, ?)
		ON CONFLICT (id) DO UPDATE SET name = excluded.name, platform = excluded.platform, access = excluded.access,
			paired_at = excluded.paired_at
		WHERE mobile_devices.feishu_account_key = excluded.feishu_account_key AND mobile_devices.public_key = excluded.public_key`,
		device.ID, device.Name, device.Platform, device.PublicKey, device.Access, device.PairedAt, device.FeishuAccountKey)
	changed, err := mobileChangedRow(result, err)
	if err == nil && !changed {
		return errors.New("the device key is already bound to a different identity")
	}
	return err
}

func (s *Store) RemoveFeishuDevices(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM mobile_devices WHERE feishu_account_key != ''`)
	return err
}

func (s *Store) SetMobileAccess(ctx context.Context, id, access string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE mobile_devices SET access = ? WHERE id = ?`, access, id)
	return mobileChangedRow(result, err)
}

func (s *Store) MarkMobileSeen(ctx context.Context, id string, at int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE mobile_devices SET last_seen_at = ? WHERE id = ?`, at, id)
	return err
}

func (s *Store) RevokeMobileDevice(ctx context.Context, id string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM mobile_devices WHERE id = ?`, id)
	return mobileChangedRow(result, err)
}

func mobileChangedRow(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}
