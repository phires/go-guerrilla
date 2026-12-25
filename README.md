
Go-Guerrilla SMTP Daemon
====================

A lightweight SMTP server written in Go, made for receiving large volumes of mail.
To be used as a package in your Go project, or as a stand-alone daemon by running the "guerrillad" binary.

Originally written by [Flashmob](https://github.com/flashmob).

Supports MySQL, Redis, [S3](#saving-email-to-s3) and [Azure Blob Storage](#saving-email-to-azure-blob-storage)
out of the box. Third-party _processors_ include
[MailDir](https://github.com/flashmob/maildir-processor) and [FastCGI](https://github.com/flashmob/fastcgi-processor).
See below for a list of available processors.

![Go Guerrilla](/GoGuerrilla.png)

### What is Go-Guerrilla?

Go-Guerrilla accepts incoming email over SMTP and passes it to a configurable
backend for storage or processing. It does not send outgoing mail.

The software also includes a modular backend implementation, which can extend the email
processing functionality to whatever needs you may require. We refer to these modules as 
"_Processors_". Processors can be chained via the config to perform different tasks on 
received email, or to validate recipients.

See the list of available _Processors_ below.

For more details about the backend system, see the:
[Backends, configuring and extending](https://github.com/phires/go-guerrilla/wiki/Backends,-configuring-and-extending) page.

### License

The software is using MIT License (MIT) - contributors welcome.
The S3 processor uses the MinIO Go client under the [Apache License 2.0](third_party/minio-go/LICENSE).
See the [MinIO notice](third_party/minio-go/NOTICE).
The AzureBlob processor uses the [MIT-licensed Azure SDK for Go](third_party/azure-sdk-for-go/LICENSE.txt).

### Features

#### Main Features

- Multi-server. Can spawn multiple servers, all sharing the same backend
for saving email.
- Config hot-reloading. Add/Remove/Enable/Disable servers without restarting. 
Reload TLS configuration, change most other settings on the fly.
- Graceful shutdown: Minimise loss of email if you need to shutdown/restart.
- Be a gentleman to the garbage collector: resources are pooled & recycled where possible.
- Modular [Backend system](https://github.com/phires/go-guerrilla/wiki/Backends,-configuring-and-extending) 
- Modern TLS support (STARTTLS or SMTPS).
- SMTP `DATA` and [RFC 3030 CHUNKING and BINARYMIME](#receiving-mail-with-bdat).
- Can be [used as a package](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package) in your Go project. 
Get started in just a few lines of code!
- [Fuzz tested](https://github.com/phires/go-guerrilla/wiki/Fuzz-testing). 
[Auto-tested](https://travis-ci.org/phires/go-guerrilla). Battle Tested.

#### Backend Features

- Arranged as workers running in parallel, using a producer/consumer type structure, 
 taking advantage of Go's channels and go-routines. 
- Modular [backend system](https://github.com/phires/go-guerrilla/wiki/Backends,-configuring-and-extending)
 structured using a [decorator-like pattern](https://en.wikipedia.org/wiki/Decorator_pattern) which allows the chaining of components (a.k.a. _Processors_) via the config.  
- Built-in storage for MySQL, Redis, S3 and Azure Blob Storage, plus third-party processors.

#### Receiving mail with BDAT

Go-Guerrilla advertises `CHUNKING` in its `EHLO` reply by default. After
`MAIL FROM` and at least one accepted `RCPT TO`, a client can send
`BDAT <size> [LAST]` followed immediately by exactly that many bytes.
Each successful chunk gets a `250` reply. The final chunk can be empty
(`BDAT 0 LAST`). See [RFC 3030, section 2](https://www.rfc-editor.org/rfc/rfc3030.html#section-2).

The server buffers the message in memory. `max_size` applies to the sum of
all chunk payloads, including CRLF. The save processors run once, on `LAST`.
Use `RSET` to abandon an unfinished message or recover after a rejected
chunk. If the server cannot determine a chunk's length or the command
lacks CRLF, it sends `501` and closes the connection.

#### Enabling BINARYMIME

**BINARYMIME is off by default.** The server omits it from `EHLO` and rejects
`BODY=BINARYMIME` with `555`. Ordinary `BDAT` and `DATA` remain available.
Before enabling it, check that every processor and storage system can preserve
arbitrary bytes. For `Sql` and the SQL fallback of `GuerrillaRedisDB`, follow
the [MySQL schema and migration guide](schema/mysql/README.md).

Set `"enable_binarymime": true` in each relevant entry of `servers`
(`ServerConfig.EnableBinaryMIME` in Go). On a new connection, check for both
`CHUNKING` and `BINARYMIME` in the `EHLO` reply, then send
`MAIL FROM:<sender@example.org> BODY=BINARYMIME`.
This transaction requires `BDAT`. A `DATA` command returns `503`
and requires `RSET`. A new transaction can use `DATA` again.
See [RFC 3030, section 3](https://www.rfc-editor.org/rfc/rfc3030.html#section-3).

When `Envelope.BinaryMIME` is true, processors must preserve every byte of
`Envelope.Data`, including NULs and invalid UTF-8. The `Header` processor
prepends CRLF delivery headers. The `Debugger` logs the message size instead
of writing binary content to the log.

The setting controls negotiation only. If the sender omits the `BODY` parameter,
a `Content-Transfer-Encoding: binary` header alone does not cause rejection
or set `Envelope.BinaryMIME`.
Go-Guerrilla does not generate an automatic delivery status notification
for this mismatch.

### Roadmap / Contributing 

Pull requests / issue reporting & discussion / code reviews always welcome. 

Getting started
===========================

(Assuming that you have GNU make and latest Go on your system)

#### Dependencies

Go-Guerrilla requires Go 1.26 or later and uses Go Modules for dependency management.
Build with a current, patched Go release to pick up TLS updates.

To build the binary run:

```
$ make guerrillad
```

This will create a executable file named `guerrillad` that's ready to run.
See the [build notes](https://github.com/phires/go-guerrilla/wiki/Build-Notes) for more details.

Next, copy the `goguerrilla.conf.sample` file to `goguerrilla.conf.json`.
Replace the example domains in `allowed_hosts` with the domains you receive
mail for and set `host_name` and `primary_mail_host` to your server's hostname.
Choose a writable path for `pid_file`. Set `tls.private_key_file` and
`tls.public_key_file` to your key and certificate chain. For local testing
without a certificate, set both `start_tls_on` and `tls_always_on` to false.

Next, run your server like this:

`$ ./guerrillad serve`

The configuration options are detailed on the [configuration page](https://github.com/phires/go-guerrilla/wiki/Configuration). 
The main takeaway here is:

The default configuration uses 3 _processors_, they are set using the `save_process` 
config option. Notice that it contains the following value: 
`"HeadersParser|Header|Debugger"` - this means, once an email is received, it will
first go through the `HeadersParser` processor where headers will be parsed.
Next, it will go through the `Header` processor, where delivery headers will be added.
Finally, it will finish at the `Debugger` which will log some debug messages.

Where to go next?

- Try setting up an [example configuration](https://github.com/phires/go-guerrilla/wiki/Configuration-example:-save-to-Redis-&-MySQL) 
which saves email bodies to Redis and metadata to MySQL.
- Try importing some of the 'vendored' processors into your project. See [MailDiranasaurus](https://github.com/flashmob/maildiranasaurus)
as an example project which imports the [MailDir](https://github.com/flashmob/maildir-processor) and [FastCGI](https://github.com/flashmob/fastcgi-processor) processors.
- Try hacking the source and [create your own processor](https://github.com/phires/go-guerrilla/wiki/Backends,-configuring-and-extending).
- Once your daemon is running, you might want to stup [log rotation](https://github.com/phires/go-guerrilla/wiki/Automatic-log-file-management-with-logrotate).



Use as a package
============================
Go-Guerrilla can be imported and used as a package in your Go project.

### Quickstart


#### 1. Import the guerrilla package
```go
import (
    "github.com/phires/go-guerrilla"
)


```

After adding the import, run `go mod tidy` in your project to resolve the dependencies.

#### 2. Start a server

This will start a server with the default settings, listening on `127.0.0.1:2525`


```go

d := guerrilla.Daemon{}
err := d.Start()

if err == nil {
    fmt.Println("Server Started!")
}
```

`d.Start()` *does not block* after the server has been started, so make sure that you keep your program busy.

The defaults are: 
* Server listening to 127.0.0.1:2525
* use your hostname to determine your which hosts to accept email for
* 100 maximum clients
* 10MB max message size 
* log to Stderror, 
* log level set to "`debug`"
* timeout to 30 sec 
* Backend configured with the following processors: `HeadersParser|Header|Debugger` where it will log the received emails.

Next, you may want to [change the interface](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#starting-a-server---custom-listening-interface) (`127.0.0.1:2525`) to the one of your own choice.

#### API Documentation topics

Please continue to the [API documentation](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package) for the following topics:


- [Suppressing log output](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#starting-a-server---suppressing-log-output)
- [Custom listening interface](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#starting-a-server---custom-listening-interface)
- [What else can be configured](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#what-else-can-be-configured)
- [Backends](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#backends)
    - [About the backend system](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#about-the-backend-system)
    - [Backend Configuration](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#backend-configuration)
    - [Registering a Processor](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#registering-a-processor)
- [Loading config from JSON](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#loading-config-from-json)
- [Config hot-reloading](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#config-hot-reloading)
- [Logging](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#logging-stuff)
- [Log re-opening](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#log-re-opening)
- [Graceful shutdown](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#graceful-shutdown)
- [Pub/Sub](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#pubsub)
- [More Examples](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#more-examples)

Use as a Daemon
==========================================================

### Manual for using from the command line

- [guerrillad command](https://github.com/phires/go-guerrilla/wiki/Running-from-command-line#guerrillad-command)
    - [Starting](https://github.com/phires/go-guerrilla/wiki/Running-from-command-line#starting)
    - [Re-loading configuration](https://github.com/phires/go-guerrilla/wiki/Running-from-command-line#re-loading-the-config)
    - [Re-open logs](https://github.com/phires/go-guerrilla/wiki/Running-from-command-line#re-open-log-file)
    - [Examples](https://github.com/phires/go-guerrilla/wiki/Running-from-command-line#examples)

### SMTP greeting

By default, each listener greets clients with `220 <host_name>`. To append
text, set `smtp_banner` in that listener's entry in `servers` (Go field
`ServerConfig.SMTPBanner`). For example, `"host_name": "mail.example.org"` and
`"smtp_banner": "ESMTP ready"` produce `220 mail.example.org ESMTP ready`.
Omit `smtp_banner` or set it to `""` to send just the code and hostname.

Use one line of printable ASCII or tabs. The full greeting, including the code,
hostname and CRLF, must fit in 512 bytes. Changes apply to new connections
after a configuration reload. HELO, EHLO and STARTTLS replies are independent
of this setting.

### TLS and post-quantum key exchange

Each listener uses the same TLS settings for STARTTLS (`start_tls_on`) and
implicit TLS (`tls_always_on`). STARTTLS lets the sender choose whether to
upgrade. Implicit TLS starts the handshake before the SMTP greeting.

* With `tls.protocols` omitted, the minimum is now TLS 1.2 and Go chooses the
  highest version both sides support. An explicit list sets the minimum and
  optionally the maximum. The sample STARTTLS listener requires TLS 1.3
  (`"protocols": ["tls1.3"]`) for encrypted sessions.
* Omit `tls.curves` to use [Go's default key exchange groups](https://pkg.go.dev/crypto/tls#Config).
  TLS 1.3 can then negotiate hybrid `X25519MLKEM768` with compatible senders.
  Other senders can still use classical key exchange. If you copied an older
  sample, remove its classical-only `curves` list and any TLS 1.2 maximum.
  An explicit list replaces Go's defaults and can include `X25519MLKEM768`.
* Omit `tls.ciphers` to use Go's defaults. This setting only controls TLS 1.2
  and earlier. Go selects TLS 1.3 cipher suites automatically. If any entry
  appears in [Go's insecure cipher suite list](https://pkg.go.dev/crypto/tls#InsecureCipherSuites),
  the listener rejects the configuration, even if other entries are valid.
  Remove those entries before upgrading. A rejected reload keeps the previous
  TLS settings active.

At debug level, look for `key exchange=X25519MLKEM768` to confirm a hybrid
handshake. This protects the connection to this listener. Certificate
signatures and end-to-end message encryption are separate concerns.

### Other topics

- [Using Nginx as a proxy](https://github.com/phires/go-guerrilla/wiki/Using-Nginx-as-a-proxy)
- [Using HAProxy](https://github.com/phires/go-guerrilla/wiki/Using-HAProxy)
- [Testing STARTTLS](https://github.com/phires/go-guerrilla/wiki/Running-from-command-line#testing-starttls)
- [Benchmarking](https://github.com/phires/go-guerrilla/wiki/Profiling#benchmarking)



Email Processing Backend
=====================

The main job of a Go-Guerrilla backend is to validate recipients and deliver emails. The term
"delivery" is often synonymous with saving email to secondary storage.

The default backend implementation manages multiple workers. These workers are composed of 
smaller components called "Processors" which are chained using the config to perform a series of steps.
Each processor specifies a distinct feature of behaviour. For example, a processor may save
the emails to a particular storage system such as MySQL, or it may add additional headers before 
passing the email to the next _processor_.

To extend or add a new feature, one would write a new Processor, then add it to the config.
There are a few default _processors_ to get you started.


### Included Processors

| Processor | Description |
|-----------|-------------|
|Compressor|Sets a zlib compressor that other processors can use later|
|Debugger|Logs the email envelope to help with testing|
|Hasher|Processes each envelope to produce unique hashes to be used for ids later|
|Header|Add a delivery header to the envelope|
|HeadersParser|Parses MIME headers and also populates the Subject field of the envelope|
|MySQL|Saves the emails to MySQL.|
|Redis|Saves the email data to Redis.|
|[S3](#saving-email-to-s3)|Saves each message to Amazon S3 or an S3-compatible service.|
|[AzureBlob](#saving-email-to-azure-blob-storage)|Saves each message as an Azure block blob.|
|GuerrillaRedisDB|Stores the compressed message in Redis and batches metadata inserts into SQL. If the Redis write fails, SQL also stores the message. Only the first recipient is processed.|

### Observing messages during receipt

The default `processing_mode` is `legacy`. Existing configurations keep their
current behavior. To observe incoming messages, add these settings to your
existing `backend_config`. Keep your usual `save_process` and `validate_process`.

```json
{
    "processing_mode": "hybrid",
    "stream_process": "StreamChecksum|StreamMetrics",
    "stream_error_policy": "observe",
    "stream_timeout": "3m"
}
```

In hybrid mode the server sends copies of incoming bytes to an asynchronous
processor chain. It still buffers the whole message in `Envelope.Data` and
calls `save_process` once after receipt. Only the classic backend determines
the SMTP delivery reply. To switch back, remove the four settings above.

* `StreamChecksum` logs the SHA-256 digest. `StreamMetrics` logs the byte
  count and elapsed time. Match the info log entries using `stream_id`, which
  is unique within the running process. The initial `queue_id` can repeat or
  change during a save.
* The first processor sees the same input as `Envelope.Data`, before any delivery
  headers are added. DATA removes dot-stuffing and normalizes CRLF to LF.
  BDAT preserves all payload bytes, including BINARYMIME. A single stream spans
  all chunks through LAST.
* Observation is best effort. The gateway allows 64 simultaneous observations,
  each with eight queued blocks of up to 32 KiB. A full queue has a total wait
  budget of 10 ms per message. Overload, observer errors and timeouts skip
  or abort observation and produce a warning or error in the log. The default
  `stream_timeout` covers three minutes from the start of receipt, independently
  of `gw_save_timeout`.
* An observation can finish even if the subsequent save fails. Use this mode
  for diagnostics. For direct delivery, use [stream mode](#streaming-directly-to-object-storage).

### Streaming directly to object storage

Set `processing_mode` to `stream` to store incoming mail without accumulating
the message in `Envelope.Data`. Remove `save_process` and end `stream_process`
with exactly one of `StreamS3` or `StreamAzureBlob`. The usual `validate_process`
still runs at RCPT time. The server rejects a mixed save configuration at startup.
The default mode remains `legacy`.

For S3, configure [the bucket and credentials](#saving-email-to-s3) and allow
the daemon to abort incomplete multipart uploads (`s3:AbortMultipartUpload`).

```json
{
    "backend_config": {
        "processing_mode": "stream",
        "stream_process": "StreamChecksum|StreamS3",
        "save_workers_size": 4,
        "stream_timeout": "3m",
        "gw_save_timeout": "30s",
        "s3_endpoint": "s3.amazonaws.com",
        "s3_bucket_name": "example-incoming-mail",
        "s3_region": "eu-central-1",
        "s3_prefix": "inbox/"
    }
}
```

For Azure, use [the same account and credentials as AzureBlob](#saving-email-to-azure-blob-storage).
This example also compresses the message.

```json
{
    "backend_config": {
        "processing_mode": "stream",
        "stream_process": "StreamHeadersParser|StreamCompressor|StreamAzureBlob",
        "save_workers_size": 4,
        "azure_storage_account": "mymailstorage",
        "azure_container": "incoming-mails",
        "azure_prefix": "inbox/"
    }
}
```

Each transaction creates one object under the configured prefix, even with
multiple recipients. The final SMTP `250` includes the new random ID used in
the object name. The input follows the same DATA and BDAT rules as hybrid
mode. There is no classic `Header` or `Hasher` step. Objects have content type
`message/rfc822`, or `application/zlib` when using `StreamCompressor`.

* Each active delivery queues up to eight 32 KiB blocks. The storage processor
  buffers up to 5 MiB for S3 or 1 MiB for Azure, staging each full block during
  receipt. Shorter messages use one PUT at completion. Allow extra memory for
  the SDK, part metadata and optional processors. `StreamHeadersParser` can
  buffer about 10 MiB of headers and parses up to 1,000 fields.
* `save_workers_size` limits concurrent deliveries from the first DATA or BDAT
  read through completion (default 1). A full queue slows the SMTP reader.
  `stream_timeout` covers the entire stream (default 3 minutes). Once input
  ends, `gw_save_timeout` also limits the remaining wait (default 30 seconds).
* Only the DATA terminator or `BDAT LAST` triggers publication. Earlier BDAT
  replies acknowledge individual chunks. Incomplete input or RSET cancels
  the upload. The gateway attempts to abort S3 multipart uploads and leaves
  uncommitted Azure blocks to expire.
* The only supported `stream_error_policy` here is `required` (the default).
  The server waits for storage confirmation before accepting the message.
  A busy gateway, processor failure, name conflict or upload timeout returns
  `451` without falling back to a buffered save. After a BDAT failure send
  RSET before starting another message. A retry can create a second object
  if confirmation of a successful write was lost.

When switching between buffered and stream delivery, let active transfers
finish before reloading the backend. A BDAT transaction interrupted by the
switch receives `451` and must be retried from the beginning.

### Parsing headers and compressing the stream

For a checksum of the original message and a byte count of the compressed
message, add these settings to your existing `backend_config`.

```json
{
    "processing_mode": "hybrid",
    "stream_process": "StreamHeadersParser|StreamChecksum|StreamCompressor|StreamMetrics"
}
```

`StreamHeadersParser` passes the bytes through unchanged. It buffers only
the header through the first empty line and applies the same size, field
count and subject decoding rules as `HeadersParser`. The observation log
reports the number of distinct header names or a warning, without recording
header values. Missing or invalid headers still allow compression and delivery.
Configure this parser at most once, before `StreamCompressor`.

`StreamCompressor` writes one zlib stream at `BestSpeed` across all blocks
of a message. The next processor receives compressed bytes, including the
final zlib checksum on completion. To measure the original size instead,
place `StreamMetrics` before the compressor. In hybrid mode the gateway
discards the final stream output and the classic save chain still receives
the original message. In stream mode the storage processor saves the output.

### Custom stream processors

To add a processor, register a [StreamProcessorConstructor](backends/stream.go)
with `Daemon.AddStreamProcessor` before startup. The gateway creates a new
chain for each message and passes each constructor a metadata snapshot.
Forward writes to the supplied `io.Writer` and honor context cancellation.
On complete input the gateway calls `Commit` from left to right so each
processor can flush to the next. On reset, disconnect during receipt,
rejected input, backend shutdown or failure, it calls `Abort` on all opened
processors that have yet to commit. A processor that ignores cancellation
can occupy a slot and delay backend shutdown until the shutdown timeout.

When `StreamHeadersParser` is upstream, call
`headers, ready := backends.StreamHeadersFromContext(ctx)` from `Write` or
`Commit` with the constructor's context. Once `ready` is true, the snapshot
contains `headers.Header` (MIME fields), `headers.Subject` (decoded subject)
and `headers.Err` (any parse error). The parser publishes the result before
forwarding the block containing the separator. If the separator never arrives,
the error is available at the latest during downstream `Commit`.

### Object storage

For buffered delivery in legacy or hybrid mode, put `S3` or `AzureBlob` last
in `save_process`. Each SMTP transaction writes one
`message/rfc822` object, even with multiple recipients. The object contains
the headers and body as received by the backend, including MIME attachments.
`DATA` removes dot-stuffing and normalizes line endings to LF.
`BDAT` preserves the payload bytes, including leading dots and CRLF.
Add `Header` after `Hasher` to include Go-Guerrilla's delivery headers.

Both examples store mail under `inbox/<queue-id>`. The prefix is optional and used
verbatim. The ID in the SMTP reply is the first hash from `Hasher`. If you omit
`Hasher`, the storage processor generates a fresh ID for each message.

The processor uses the time remaining in `gw_save_timeout` and only reports
success after storage confirms the write. Upload errors, name conflicts and
timeouts return SMTP `451` so the sender can retry. If the object was written
but its acknowledgement was lost, a retry may store another copy.

### Saving email to S3

Create a private bucket and set `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`
in the daemon's environment. For temporary credentials, also set `AWS_SESSION_TOKEN`.
Replace the `backend_config` section in your configuration with the example below,
using your own bucket and region.

```json
{
    "backend_config": {
        "save_process": "Hasher|S3",
        "s3_endpoint": "s3.amazonaws.com",
        "s3_bucket_name": "example-incoming-mail",
        "s3_region": "eu-central-1",
        "s3_prefix": "inbox/",
        "gw_save_timeout": "30s"
    }
}
```

- Set `s3_endpoint` to a host with an optional port, such as `minio.example.org:9000`.
  TLS is on by default. Use `"s3_use_tls": false` only for a trusted HTTP endpoint.
- With a region set, the processor writes directly to the existing bucket using
  [`s3:PutObject`](https://docs.aws.amazon.com/AmazonS3/latest/API/API_PutObject.html).
  Without a region, the client may need to look up the bucket location.
  Set `"s3_create_bucket": true` to check for the bucket at startup and create it
  if missing. This requires additional permissions.
- To supply credentials in the config, set both `s3_access_key_id` and
  `s3_secret_access_key`, plus `s3_session_token` if needed. These take precedence
  over the environment. Credentials are read when the backend starts.
  Restart the daemon after changing its environment.

### Saving email to Azure Blob Storage

Create a private container and grant the daemon's identity write access to it.
For example, assign [Storage Blob Data Contributor](https://learn.microsoft.com/en-us/azure/storage/blobs/storage-quickstart-blobs-go)
at container scope. Set the storage account name and container in `backend_config`.

```json
{
    "backend_config": {
        "save_process": "Hasher|AzureBlob",
        "azure_storage_account": "mymailstorage",
        "azure_container": "incoming-mails",
        "azure_prefix": "inbox/",
        "gw_save_timeout": "30s"
    }
}
```

With `azure_storage_account` set, the processor uses the public Azure endpoint
`https://<account>.blob.core.windows.net` and the SDK's
[`DefaultAzureCredential`](https://learn.microsoft.com/en-us/azure/developer/go/sdk/authentication/credential-chains).
For a managed identity, set `AZURE_TOKEN_CREDENTIALS=ManagedIdentityCredential`
to select it explicitly.

Alternatively, omit `azure_storage_account` and set `AZURE_STORAGE_CONNECTION_STRING`
in the daemon's environment. Supply a full connection string with an account key
or a shared access signature (SAS). Restart the daemon after changing its environment.
HTTPS is required except for loopback IP addresses used by local emulators such
as [Azurite](https://learn.microsoft.com/en-us/azure/storage/common/storage-use-azurite).

The processor does not create or list containers. It checks access when writing
the message. For large messages, all blocks must be committed before acceptance.

### Available Processors

The following processors can be imported to your project, then use the
[Daemon.AddProcessor](https://github.com/phires/go-guerrilla/wiki/Using-as-a-package#registering-a-processor) function to register, then add to your config.

| Processor | Description |
|-----------|-------------|
|[MailDir](https://github.com/flashmob/maildir-processor)|Save emails to a maildir. [MailDiranasaurus](https://github.com/flashmob/maildiranasaurus) is an example project|
|[FastCGI](https://github.com/flashmob/fastcgi-processor)|Deliver email directly to PHP-FPM or a similar FastCGI backend.|
|[WildcardProcessor](https://github.com/DevelHell/wildcard-processor)|Use wildcards for recipients host validation.|
|[GmailProcessor](https://github.com/greystonedevelopers/gmailprocessor)    | Bridge from SMTP to Google API|                                                                                   |


Have a processor that you would like to share? Submit a PR to add it to the list!

Releases
========

Current release: 1.6.6, tagged on Jun 6, 2024 

Next Planned release: 2.0.0 - TBA

See our [change log](https://github.com/phires/go-guerrilla/wiki/Change-Log) for change and release history


Using Nginx as a proxy
======================

For such purposes as load balancing, terminating TLS early,
 or supporting SSL versions not supported by Go (highly not recommended if you
 want to use older TLS/SSL versions), 
 it is possible to [use NGINX as a proxy](https://github.com/phires/go-guerrilla/wiki/Using-Nginx-as-a-proxy).

When go-guerrilla sits behind nginx, or any other proxy that speaks the
[XCLIENT](https://www.postfix.org/XCLIENT_README.html) extension, set `"xclient_on": true`
on that server so the proxy can pass on the real client's IP address and HELO name.
Whatever a peer sends in XCLIENT ends up in the `Received` header, the logs and any SPF
check, so the command is only honoured once per connection, outside a mail transaction,
and only with a syntactically valid address. Restrict the peers that may use it with
`"xclient_authorized_hosts": ["10.0.0.5", "192.0.2.0/24"]` (IP addresses or CIDR networks,
the equivalent of Postfix's `smtpd_authorized_xclient_hosts`). With that list empty, every
peer that can reach the server may use XCLIENT, so make sure such a server is only
reachable through the proxy.

The same goes for a load balancer that speaks the
[PROXY protocol](https://www.haproxy.org/download/1.8/doc/proxy-protocol.txt) (v1), such as
HAProxy: set `"proxyon": true` on that server and it takes the client's IP address from the
PROXY header that starts each connection. Restrict the peers that may send that header with
`"proxy_authorized_hosts": ["10.0.0.5", "192.0.2.0/24"]`; a connection from any other peer
is closed before its header is read. With that list empty, the header is accepted from every
peer that can reach the server.

When both are enabled on one server, `xclient_authorized_hosts` is matched against the
address from the PROXY header only if `proxy_authorized_hosts` is set, that is, only if the
header came from a proxy you listed. Otherwise it is matched against the address of the
connecting peer itself, so that an unverified PROXY header cannot be used to pass as an
authorized XCLIENT host.

> **Deprecated: `xclient_on` or `proxyon` without a list of authorized hosts.**
> Leaving `xclient_authorized_hosts` or `proxy_authorized_hosts` empty still lets every peer
> use XCLIENT or send a PROXY header, so that existing configurations keep working. The
> server logs a `DEPRECATED` warning for it at startup and on every config reload.
> **An upcoming release will turn this around: an empty list will mean that no peer is
> authorized**, and a server configured this way will stop accepting XCLIENT, or, with
> `proxyon`, any connection at all. Add the lists now. If every peer really is meant to be
> authorized, say so explicitly with `["0.0.0.0/0", "::/0"]`; that keeps working and
> silences the warning.



Credits
=======

Project Lead: 
-------------
Philipp Resch, Contact: phil@2kd.de

Former Project Lead:
--------------------
Flashmob, Contact: flashmob@gmail.com

Major Contributors: 
-------------------

* Reza Mohammadi https://github.com/remohammadi
* Jordan Schalm https://github.com/jordanschalm 

Thanks to:
----------
* https://github.com/dvcrn
* https://github.com/athoune
* https://github.com/Xeoncross

... and anyone else who opened an issue / sent a PR / gave suggestions!
