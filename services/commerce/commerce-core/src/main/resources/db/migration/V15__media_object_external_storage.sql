-- Object storage keeps metadata in MySQL and bytes in S3/MinIO; legacy rows
-- that still carry inline bytes remain valid because bytes becomes nullable.
ALTER TABLE media_object MODIFY COLUMN bytes MEDIUMBLOB NULL;
