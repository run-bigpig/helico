ALTER TABLE mobile_devices ADD COLUMN feishu_account_key TEXT NOT NULL DEFAULT '';
ALTER TABLE mobile_devices ADD COLUMN feishu_pairing_id TEXT NOT NULL DEFAULT '';
CREATE INDEX mobile_devices_feishu_account ON mobile_devices(feishu_account_key) WHERE feishu_account_key != '';
