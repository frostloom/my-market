-- Accounts for the compose stack's Java units.
--
-- There is one database (`commerce`) but three authorities writing it, and the
-- plan forbids one authority writing another's tables. MySQL enforces that
-- through grants, so each account is granted exactly the tables its module's
-- migrations create — not the whole database.
--
-- The table lists are not repeated here: `commerce-grant` derives them from the
-- migration files (the migrations are the authority on which table belongs to
-- which module) and issues the grants after `commerce-migrate` (Flyway) has
-- applied them. This file only creates the accounts, with no privilege at all
-- until the grant step runs.
--
-- Why not separate databases: the schema split is a deployment concern, and
-- the hazard the constraint names — a bug in one authority silently writing
-- another's table — is closed by the grants. Splitting the databases is a
-- separate change to every store and every test fixture.

CREATE DATABASE IF NOT EXISTS commerce
    CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

-- `commerce` is the edge/BFF process: it writes the core tables (messaging,
-- governance) and reads the three trade facts a conversation's context needs.
-- `trade` is trade-service: it writes the trade tables and nothing else.
CREATE USER IF NOT EXISTS 'commerce'@'%' IDENTIFIED BY 'commerce';
CREATE USER IF NOT EXISTS 'trade'@'%' IDENTIFIED BY 'trade';
FLUSH PRIVILEGES;
