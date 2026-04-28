-- Reverse 0001_init. Local dev only; production schema migrations are
-- forward-only unless trivially safe to roll back.

DROP TABLE IF EXISTS users;
DROP TABLE IF EXISTS runs;
DROP TABLE IF EXISTS k8s_jobs;
DROP TABLE IF EXISTS repos;
DROP TABLE IF EXISTS logs;
DROP TABLE IF EXISTS runners;
DROP TABLE IF EXISTS jobs;
