-- Private Task9 seed: callers MUST validate SQL+Redis ownership first.
-- Per-run fixed distinct windows make (goods_id,start_at,end_at) idempotent.
-- Never reset stock/counters on an already-used activity.
USE ai_gateway;
DELIMITER //
DROP PROCEDURE IF EXISTS r4_seed_seckill//
CREATE PROCEDURE r4_seed_seckill()
BEGIN
 DECLARE n INT DEFAULT 0;
 DECLARE total INT;
 DECLARE starts DATETIME(3);
 DECLARE ends DATETIME(3);
 DECLARE activity BIGINT UNSIGNED;
 IF NOT EXISTS (SELECT 1 FROM r4_verification_ownership WHERE project='my-market-r4-verify' AND owner='task9-020a775-r4-seckill') THEN
  SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='refusing unowned database';
 END IF;
 IF @r4_run IS NULL OR @r4_run NOT LIKE 'r4seed-%' OR @r4_now IS NULL THEN
  SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='owned run and fixed clock required';
 END IF;
 WHILE n < 3 DO
  SET total=CASE n WHEN 0 THEN 2 WHEN 1 THEN 100 ELSE 5 END;
  SET starts=DATE_ADD(DATE_ADD(@r4_now,INTERVAL (CASE n WHEN 2 THEN 60 ELSE -1 END) MINUTE),INTERVAL n*1000 MICROSECOND);
  SET ends=DATE_ADD(DATE_ADD(@r4_now,INTERVAL (CASE n WHEN 2 THEN 180 ELSE 120 END) MINUTE),INTERVAL n*1000 MICROSECOND);
  SET activity=(SELECT activity_id FROM r4_owned_activities WHERE run_id=@r4_run AND purpose=CONCAT('stock',total) LIMIT 1);
  IF activity IS NULL THEN
   IF EXISTS(SELECT 1 FROM market.seckill_activities WHERE goods_id=113 AND start_at=starts AND end_at=ends) THEN
    SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='window already belongs to another run';
   END IF;
   INSERT INTO market.seckill_activities(goods_id,seckill_price_cent,total_stock,start_at,end_at,status) VALUES(113,100,total,starts,ends,1);
   SET activity=LAST_INSERT_ID();
   INSERT INTO r4_owned_activities VALUES(activity,'task9-020a775-r4-seckill',CONCAT('stock',total),@r4_run);
  END IF;
  SET n=n+1;
 END WHILE;
 SELECT activity_id,purpose,run_id FROM r4_owned_activities WHERE run_id=@r4_run ORDER BY activity_id;
END//
CALL r4_seed_seckill()//
DROP PROCEDURE r4_seed_seckill//
DELIMITER ;
