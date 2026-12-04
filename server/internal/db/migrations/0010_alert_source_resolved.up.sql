-- When the source reported an alert over while the alert asked to be closed by a
-- person (label close=manual) and nobody had acknowledged it yet: the alert stays
-- open, and this records the recovery it is holding back. Additive, like 0009.
ALTER TABLE alerts ADD COLUMN source_resolved_at TEXT;
