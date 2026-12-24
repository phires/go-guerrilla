# Preparing MySQL for BINARYMIME

Leave `enable_binarymime` off until the write and read paths have passed a
binary round trip. Go-Guerrilla never changes the schema during startup or
reload. All listeners share the backend.

The default `Sql` insert writes the message to `mail`. `GuerrillaRedisDB`
also needs this column when Redis fails. The `body` column describes storage
and compression. Leave it unchanged. If you use custom `sql_insert` or
`sql_values`, check the corresponding column and any conversions yourself.

## New table

[new_mail.sql](new_mail.sql) creates an example InnoDB table for both default
inserts. Run it in an empty schema and set `backend_config.mail_table` to
`new_mail`. The table uses `LONGBLOB` to store the original bytes. Readers
should fetch `mail` as bytes and handle the existing compression markers.

## Existing table

1. Make a restorable backup and rehearse the change on a copy. In the MySQL
   client, select the database and substitute your configured table name in
   both statements below. Run the client from the repository root.

   ```sql
   SET @mail_table = 'new_mail';
   SHOW CREATE TABLE `new_mail`;
   SOURCE schema/mysql/prepare-binarymime.sql
   ```

2. [prepare-binarymime.sql](prepare-binarymime.sql) only reads metadata.
   Review its `migration_preview`. A sufficiently large binary column can
   stay in place. For a plain text column the preview proposes a change to
   `LONGBLOB` preserving nullability. Check defaults, comments, constraints,
   indexes and triggers before applying it. MySQL [MODIFY COLUMN](https://dev.mysql.com/doc/refman/8.4/en/alter-table.html)
   requires restating the column attributes you want to keep.

3. Use strict SQL mode to catch [truncation](https://dev.mysql.com/doc/refman/8.4/en/blob.html).
   Size the column for the largest listener's `max_size`, delivery headers and
   any compression overhead. Check [packet limits](https://dev.mysql.com/doc/refman/8.4/en/packet-too-large.html)
   on the server and clients. Allow for up to 50 rows per `GuerrillaRedisDB`
   batch during a Redis outage.

4. Schedule time and space for a possible table rebuild. Pause writes, save
   the results of the following query, apply the reviewed `ALTER TABLE`
   manually, then compare the results and rerun the preview. For large
   tables, compare ranges of `mail_id` separately.

   ```sql
   SELECT mail_id, OCTET_LENGTH(mail), SHA2(CAST(mail AS BINARY), 256)
   FROM new_mail ORDER BY mail_id;
   ```

## Verify and enable

Run the integration test on a **disposable test table** with the schema above.
It writes rows and leaves them in place. Set `TEST_DSN` to the MySQL test DSN.

```sh
go test -count=1 -run '^TestMySQLBinaryMIME$' ./backends -args \
  -sql-dsn "$TEST_DSN" -mail-table new_mail
```

The test reads back every byte value in a message larger than 64 KiB using
direct SQL, compression and a simulated Redis outage. Also test your actual
readers and a message near your configured size limit before enabling
[`enable_binarymime`](../../README.md#enabling-binarymime) on each listener.

To roll back, disable BINARYMIME, reload and let existing sessions finish.
Keep the binary column so previously accepted messages remain readable.
Converting binary data back to text can lose bytes. If a schema restore is
necessary, preserve any new messages separately before restoring the backup.
