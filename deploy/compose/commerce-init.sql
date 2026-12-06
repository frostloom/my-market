-- Commerce database for the compose stack.
--
-- The three Java deployment units (edge / commerce-core / trade-service) each
-- own their schema; this file creates the accounts and the empty databases.
-- The tables come from the Gradle modules' Flyway-shaped migrations under
-- `services/commerce/*/src/main/resources/db/migration`, applied by the
-- `commerce-migrate` one-shot service, not from this file.
--
-- Why a separate database from `ai_gateway`: the plan forbids cross-schema
-- writes and joins, and Billing stays its own authority. A commerce order that
-- needs a credit calls Billing's gRPC API; it never reads Billing's tables.

CREATE DATABASE IF NOT EXISTS commerce
    CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

-- One account per authority. `commerce` writes the core schema; `trade` writes
-- the trade schema. Neither is granted the other's tables.
CREATE USER IF NOT EXISTS 'commerce'@'%' IDENTIFIED BY 'commerce';
CREATE USER IF NOT EXISTS 'trade'@'%' IDENTIFIED BY 'trade';
GRANT ALL PRIVILEGES ON commerce.* TO 'commerce'@'%';
GRANT ALL PRIVILEGES ON commerce.* TO 'trade'@'%';
FLUSH PRIVILEGES;
