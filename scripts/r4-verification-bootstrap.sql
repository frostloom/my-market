-- Mounted only by docker-compose.r4-verify.yml, never the parent stack.
USE ai_gateway;
CREATE TABLE r4_verification_ownership (project VARCHAR(64) PRIMARY KEY, owner VARCHAR(64) NOT NULL);
INSERT INTO r4_verification_ownership VALUES ('my-market-r4-verify','task9-020a775-r4-seckill');
CREATE TABLE r4_owned_activities (activity_id BIGINT UNSIGNED PRIMARY KEY, owner VARCHAR(64) NOT NULL, purpose VARCHAR(32) NOT NULL, run_id VARCHAR(64) NOT NULL);
