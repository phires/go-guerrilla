-- Example for a new installation using the default Sql or GuerrillaRedisDB
-- insert. For an existing table, start with prepare-binarymime.sql instead.
CREATE TABLE `new_mail` (
    `mail_id` BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    `date` DATETIME NOT NULL,
    `to` VARCHAR(255) NOT NULL,
    `from` VARCHAR(255) NOT NULL,
    `subject` VARCHAR(255) NOT NULL,
    `body` VARCHAR(32) NOT NULL,
    `charset` VARCHAR(64) DEFAULT NULL,
    `mail` LONGBLOB NOT NULL,
    `spam_score` DOUBLE NOT NULL,
    `hash` VARCHAR(64) NOT NULL,
    `content_type` VARCHAR(255) NOT NULL,
    `recipient` VARCHAR(255) NOT NULL,
    `has_attach` BOOLEAN NOT NULL,
    -- Sql writes packed IP addresses. GuerrillaRedisDB writes them as text.
    `ip_addr` VARBINARY(45) NOT NULL,
    `return_path` VARCHAR(255) NOT NULL,
    `is_tls` BOOLEAN NOT NULL,
    `message_id` TEXT,
    `reply_to` VARCHAR(255) DEFAULT NULL,
    `sender` VARCHAR(255) DEFAULT NULL,
    PRIMARY KEY (`mail_id`),
    KEY `idx_hash` (`hash`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
