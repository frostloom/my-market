-- Demo catalog for the Harmony_Mall app and shared storefronts.
-- Idempotent: safe to re-run against a migrated local commerce/trade database.
-- Run: mysql -h127.0.0.1 -P3307 -uroot -proot < scripts/seed-commerce-catalog.sql

USE commerce;

INSERT INTO merchant (id, subject_id, name, status, version) VALUES
  (101, 'seed-merchant-1', '好物官方旗舰店', 'ACTIVE', 1),
  (102, 'seed-merchant-2', 'Harmony 生态优选', 'ACTIVE', 1)
ON DUPLICATE KEY UPDATE name = VALUES(name), status = 'ACTIVE';

INSERT INTO shop (id, merchant_id, name, status, version) VALUES
  (101, 101, '好物官方旗舰店', 'ACTIVE', 1),
  (102, 102, 'Harmony 生态优选', 'ACTIVE', 1)
ON DUPLICATE KEY UPDATE name = VALUES(name), status = 'ACTIVE';

INSERT INTO product (id, shop_id, name, spec, ai_product, entitlement_plan_ref,
                     entitlement_kind, status, version, images_json, attributes_json, category) VALUES
  (10001, 101, '好物 Pro 智能手表', '46mm · 曜石黑', 0, NULL, 'NONE', 'PUBLISHED', 1,
   '[]', '{"品牌":"好物","续航":"14 天","防水":"5ATM"}', '智能穿戴'),
  (10002, 101, '好物无线降噪耳机', '主动降噪 · 蓝牙 5.4', 0, NULL, 'NONE', 'PUBLISHED', 1,
   '[]', '{"品牌":"好物","降噪":"-45dB","续航":"32 小时"}', '手机数码'),
  (10003, 101, '好物便携磁吸充电宝', '轻薄磁吸 · 22.5W 快充', 0, NULL, 'NONE', 'PUBLISHED', 1,
   '[]', '{"品牌":"好物","快充":"22.5W"}', '手机数码'),
  (10004, 102, '好物手冲咖啡套装', '手冲壶 + 滤杯 + 分享壶', 0, NULL, 'NONE', 'PUBLISHED', 1,
   '[]', '{"材质":"304 不锈钢","套装":"3 件套"}', '家居生活'),
  (10005, 101, '好物香氛护手霜礼盒', '滋润不黏腻 · 淡雅橙香', 0, NULL, 'NONE', 'PUBLISHED', 1,
   '[]', '{"香型":"活力橙","净含量":"50g"}', '美妆个护'),
  (10006, 102, '好物每日坚果礼盒', '6 种坚果果干 · 独立小包', 0, NULL, 'NONE', 'PUBLISHED', 1,
   '[]', '{"规格":"20 袋","口味":"原味"}', '食品饮料'),
  (10007, 102, '好物纯棉连帽卫衣', '380g 重磅纯棉 · 宽松版型', 0, NULL, 'NONE', 'PUBLISHED', 1,
   '[]', '{"材质":"100% 纯棉","版型":"宽松"}', '潮流服饰'),
  (10008, 102, '好物钛金属保温杯', '500ml · 长效保温', 0, NULL, 'NONE', 'PUBLISHED', 1,
   '[]', '{"材质":"钛金属","容量":"500ml"}', '家居生活')
ON DUPLICATE KEY UPDATE shop_id = VALUES(shop_id), name = VALUES(name), spec = VALUES(spec),
  status = 'PUBLISHED', version = VALUES(version), images_json = VALUES(images_json),
  attributes_json = VALUES(attributes_json), category = VALUES(category);

INSERT INTO product_sku (sku_id, product_id, variant_key, name, spec, attributes_json, sort_order) VALUES
  (10001, 10001, 'default', '曜石黑 · 46mm', '曜石黑 · 46mm', '{"颜色":"曜石黑","尺寸":"46mm"}', 0),
  (100011, 10001, 'orange-46', '活力橙 · 46mm', '活力橙 · 46mm', '{"颜色":"活力橙","尺寸":"46mm"}', 1),
  (100012, 10001, 'silver-42', '星光银 · 42mm', '星光银 · 42mm', '{"颜色":"星光银","尺寸":"42mm"}', 2),
  (10002, 10002, 'default', '云雾白', '云雾白', '{"颜色":"云雾白"}', 0),
  (100021, 10002, 'orange', '好物橙', '好物橙', '{"颜色":"好物橙"}', 1),
  (10003, 10003, 'default', '5000mAh', '5000mAh', '{"容量":"5000mAh"}', 0),
  (100031, 10003, '10000mah', '10000mAh', '10000mAh', '{"容量":"10000mAh"}', 1),
  (10004, 10004, 'default', '经典套装', '手冲壶 + 滤杯 + 分享壶', '{"套装":"3 件套"}', 0),
  (10005, 10005, 'default', '单支装', '50g 单支装', '{"规格":"单支装"}', 0),
  (100051, 10005, 'trio', '三支礼盒', '50g × 3 支', '{"规格":"三支礼盒"}', 1),
  (10006, 10006, 'default', '20 袋装', '20 袋装', '{"规格":"20 袋"}', 0),
  (100061, 10006, '30-pack', '30 袋家庭装', '30 袋装', '{"规格":"30 袋"}', 1),
  (10007, 10007, 'default', '活力橙 · L', '活力橙 · L', '{"颜色":"活力橙","尺码":"L"}', 0),
  (100071, 10007, 'cream-xl', '奶油白 · XL', '奶油白 · XL', '{"颜色":"奶油白","尺码":"XL"}', 1),
  (10008, 10008, 'default', '钛银 · 500ml', '钛银 · 500ml', '{"颜色":"钛银","容量":"500ml"}', 0)
ON DUPLICATE KEY UPDATE name = VALUES(name), spec = VALUES(spec),
  attributes_json = VALUES(attributes_json), sort_order = VALUES(sort_order);

INSERT INTO sku_price (sku_id, version, price_cents) VALUES
  (10001, 1, 129900), (100011, 1, 129900), (100012, 1, 119900),
  (10002, 1, 29900), (100021, 1, 31900),
  (10003, 1, 9900), (100031, 1, 14900),
  (10004, 1, 16900),
  (10005, 1, 6900), (100051, 1, 12900),
  (10006, 1, 7990), (100061, 1, 12900),
  (10007, 1, 15900), (100071, 1, 16900),
  (10008, 1, 8900)
ON DUPLICATE KEY UPDATE price_cents = VALUES(price_cents);

-- Sample reviewer profiles and published verified-purchase reviews for the watch.
INSERT INTO customer_profile (subject_id, email, display_name, phone, avatar_url) VALUES
  ('seed-reviewer-1', 'reviewer1@harmony-mall.local', '好物体验官', '', ''),
  ('seed-reviewer-2', 'reviewer2@harmony-mall.local', '橙子同学', '', ''),
  ('seed-reviewer-3', 'reviewer3@harmony-mall.local', '数码小张', '', '')
ON DUPLICATE KEY UPDATE display_name = VALUES(display_name);

INSERT INTO review (subject_id, order_id, line_id, shop_id, rating, text, verified_purchase,
                    status, command_key, images_json, version) VALUES
  ('seed-reviewer-1', 990001, 1, 101, 5, '表盘清晰，续航很稳，戴了一周还有电，橙色表带很百搭。', 1, 'PUBLISHED', 'seed-review-1', '[]', 1),
  ('seed-reviewer-2', 990002, 1, 101, 5, '送朋友的礼物，包装很精致，运动模式也很全。', 1, 'PUBLISHED', 'seed-review-2', '[]', 1),
  ('seed-reviewer-3', 990003, 1, 101, 4, '功能很实用，消息提醒及时，希望后续增加更多表盘。', 1, 'PUBLISHED', 'seed-review-3', '[]', 1)
ON DUPLICATE KEY UPDATE rating = VALUES(rating), text = VALUES(text),
  verified_purchase = VALUES(verified_purchase), status = VALUES(status);

INSERT IGNORE INTO review_product (review_id, product_id)
SELECT id, 10001 FROM review WHERE command_key IN ('seed-review-1', 'seed-review-2', 'seed-review-3');

-- Inventory rows for the demo SKUs so checkout can reserve stock.
USE commerce;

INSERT IGNORE INTO inventory_ledger (sku_id, ordinary_available, traceable_total) VALUES
  (10001, 50, 50), (100011, 40, 40), (100012, 30, 30),
  (10002, 80, 80), (100021, 60, 60),
  (10003, 120, 120), (100031, 90, 90),
  (10004, 45, 45),
  (10005, 100, 100), (100051, 70, 70),
  (10006, 90, 90), (100061, 60, 60),
  (10007, 55, 55), (100071, 45, 45),
  (10008, 65, 65);

-- Digital-product coupon offer shown on eligible product detail pages.
INSERT INTO coupon_template (id, name, discount_cents, per_subject_limit, total_budget, claimed,
                             valid_from, valid_until, status, compensable) VALUES
  (9001, '数码产品专属优惠券', 20000, 1, 1000, 0, '2026-01-01 00:00:00', '2027-12-31 23:59:59', 'ACTIVE', 0)
ON DUPLICATE KEY UPDATE name = VALUES(name), discount_cents = VALUES(discount_cents),
  total_budget = VALUES(total_budget), valid_from = VALUES(valid_from),
  valid_until = VALUES(valid_until), status = 'ACTIVE';

-- High-end digital product so the digital-product coupon (3000 yuan threshold) is demonstrable.
INSERT INTO product (id, shop_id, name, spec, ai_product, entitlement_plan_ref,
                     entitlement_kind, status, version, images_json, attributes_json, category) VALUES
  (10009, 101, '好物 Pro Max 智能手机', '6.8 英寸 · 512GB', 0, NULL, 'NONE', 'PUBLISHED', 1,
   '[]', '{"品牌":"好物","屏幕":"6.8 英寸","存储":"512GB"}', '手机数码')
ON DUPLICATE KEY UPDATE shop_id = VALUES(shop_id), name = VALUES(name), spec = VALUES(spec),
  status = 'PUBLISHED', version = VALUES(version), attributes_json = VALUES(attributes_json),
  category = VALUES(category);

INSERT INTO product_sku (sku_id, product_id, variant_key, name, spec, attributes_json, sort_order) VALUES
  (10009, 10009, 'default', '曜石黑 · 512GB', '曜石黑 · 512GB', '{"颜色":"曜石黑","存储":"512GB"}', 0),
  (100091, 10009, 'orange-1t', '星光橙 · 1TB', '星光橙 · 1TB', '{"颜色":"星光橙","存储":"1TB"}', 1)
ON DUPLICATE KEY UPDATE name = VALUES(name), spec = VALUES(spec),
  attributes_json = VALUES(attributes_json), sort_order = VALUES(sort_order);

INSERT INTO sku_price (sku_id, version, price_cents) VALUES
  (10009, 1, 329900), (100091, 1, 369900)
ON DUPLICATE KEY UPDATE price_cents = VALUES(price_cents);

INSERT IGNORE INTO inventory_ledger (sku_id, ordinary_available, traceable_total) VALUES
  (10009, 25, 25), (100091, 15, 15);
