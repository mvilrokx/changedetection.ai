-- name: InsertBudgetAlert :execrows
-- Affects one row the first time a threshold is reported in a month and none after that, so "first" needs no
-- separate read that a concurrent caller could race.
INSERT INTO budget_alerts (month, threshold)
VALUES (?, ?)
ON CONFLICT DO NOTHING;
