-- Read-only. Select the target database first. Set @mail_table to the
-- unqualified backend_config.mail_table name if it differs from new_mail.
-- Inspect SHOW CREATE TABLE and review any proposed DDL before applying it.
SELECT DATABASE() AS target_schema, COALESCE(@mail_table, 'new_mail') AS target_table,
       @@session.sql_mode AS sql_mode, @@session.max_allowed_packet AS max_allowed_packet;

SELECT c.COLUMN_TYPE, c.CHARACTER_OCTET_LENGTH, c.IS_NULLABLE,
       CASE
           WHEN c.COLUMN_NAME IS NULL THEN 'Check database, table, column and permissions'
           WHEN t.TABLE_TYPE <> 'BASE TABLE' THEN 'Review the underlying table'
           WHEN c.DATA_TYPE = 'longblob' THEN 'Already LONGBLOB'
           WHEN c.DATA_TYPE NOT IN ('tinytext', 'text', 'mediumtext', 'longtext',
                                    'tinyblob', 'blob', 'mediumblob', 'varchar', 'varbinary')
                OR c.COLUMN_DEFAULT IS NOT NULL OR c.COLUMN_COMMENT <> '' OR c.EXTRA <> ''
                OR EXISTS (
                    SELECT 1 FROM information_schema.STATISTICS s
                    WHERE s.TABLE_SCHEMA = c.TABLE_SCHEMA AND s.TABLE_NAME = c.TABLE_NAME
                      AND s.COLUMN_NAME = c.COLUMN_NAME
                )
               THEN 'Review type, attributes and indexes manually'
           ELSE CONCAT('ALTER TABLE `', REPLACE(c.TABLE_SCHEMA, '`', '``'),
                       '`.`', REPLACE(c.TABLE_NAME, '`', '``'),
                       '` MODIFY COLUMN `mail` LONGBLOB ',
                       IF(c.IS_NULLABLE = 'YES', 'NULL', 'NOT NULL'), ';')
       END AS migration_preview
FROM (SELECT DATABASE() AS db_name, COALESCE(@mail_table, 'new_mail') AS tbl_name) target
LEFT JOIN information_schema.TABLES t
    ON t.TABLE_SCHEMA = target.db_name AND t.TABLE_NAME = target.tbl_name
LEFT JOIN information_schema.COLUMNS c
    ON c.TABLE_SCHEMA = t.TABLE_SCHEMA AND c.TABLE_NAME = t.TABLE_NAME AND c.COLUMN_NAME = 'mail';
