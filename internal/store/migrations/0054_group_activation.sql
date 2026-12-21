-- SPDX-License-Identifier: GPL-2.0-or-later

ALTER TABLE install_origin ADD COLUMN setup_pending BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE install_origin ADD COLUMN settings_version VARCHAR(64) NOT NULL DEFAULT 'initial';
