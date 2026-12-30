# Record and file-transfer API

Implemented for `release/0.16.0` on 2026-11-02.
This API supports a file-transfer-assistant UI: text, arbitrary files, durable
history, content retrieval and recovery after a lost response. It does not call
models, execute attachments, or create a chat conversation.

## Wuying Context preview

The gateway keeps `data-records/1`. On every profile of a Linux desktop
with `/opt/ac-linux-agent` or the executable `/opt/wuying-agent-runner/bin/wuying-agent-runner`,
`source: "harness-records"` switches inline writes,
new chunked uploads and filtered lists to the desktop user's `~/Context`.
Only the active API key can read the desktop workspace. Enabled profiles share
the same ordinary files with Thread. Metadata and receipts remain under each
profile. With multiple keys, new App writes use each account's private store.
The active key sees its own private records alongside workspace files.
Other keys only see their own private records. Generic data and OSS imports
keep their private storage. The profile setting `data.contextRecords` overrides
host detection only. Use `false` to disable or `true` to test in an isolated home.

On Linux, an operator can run [`yc data migrate-context`](data-records-context-migration.md)
to move eligible private App uploads into Context. Startup and API requests never
start or resume migration. Send the source filter on every Context list request.
Lists include authorized private records before and during migration. Previously
issued UUIDs continue to work for unchanged files under the original authorization.
Rerun the command to resume interrupted work or retry failed records.

- Scan regular files recursively, including hidden files and file links with
  targets inside the workspace. Skip directory links and staging files.
  A missing directory
  contributes no workspace items. The first write creates it. Text uses local `YYYY-MM-DD-HHMMSS.md`
  based on `capturedAt` or the current time. Attachments keep a sanitized name.
  Name collisions add ` (1)`, ` (2)` and so on. Only complete files are published.
- The object ID is the first 16 lowercase hex digits of SHA-256 over the UTF-8
  slash-separated relative path. Top-level filenames keep their original IDs. A rename changes the ID. A replacement can keep the
  ID while changing the hash. Refresh the list if a download changes.
- Lists use file modification time and ID in descending order. Unchanged
  migrated records retain their original time and UUID for cursor ordering. Search runs
  before pagination. Titles and text bodies are searchable for text records.
  Attachments match only their title or filename. Downloads return at most
  256 KiB per request. Clients verify the final digest.
- Upload chunks require the exact next offset. On a lost response, resume
  from the offset returned by `data.resolve`. A verified completed upload
  resolves to `object`. Removed or changed files cannot satisfy the original
  receipt. A content or commit mismatch returns HTTP 409.
- The profile stores metadata and receipts in `data/context-records.json`.
  Upload journals remain in `data/uploads`. The Context quota counts visible
  workspace files separately from private blobs. The configured upload limit
  remains in effect.

## Why a new transport

The existing data store already accepts opaque bytes and OSS imports. However,
Relay v1 denied generic reads, and its HTTP proxy returns a JSON string rather
than a binary stream. The repository's cloud uploader is migration-specific;
its `DATA_TRANSFER` contract cannot be used for arbitrary browser attachments.

| Route | Benefits | Cost / constraint |
|---|---|---|
| Inline `data.write` | One request for text / small files | Base64 expands payload |
| Chunked Relay upload / download | No new platform API; arbitrary types; resume by offset | More round trips; Base64 overhead |
| Existing OSS import | Existing large-file transfer and downloader | Caller must already have an authorized OSS upload |

Use inline for small records, chunked Relay for general browser files, and OSS
import when an existing authorized uploader is available. Chunking is an explicit
transport, not automatic fallback. No new cloud service or background worker is
required. A high-volume or high-throughput deployment should re-evaluate OSS or
a separately authorized streaming endpoint using measured Relay latency.

## Discovery and authentication

`GET /health` and gateway health advertise:

- `data.records.v1`
- `data.upload.chunked.v1`
- `data.content.chunked.v1`

All operations below use authenticated `POST /gateway/<method>`. Native Relay RPC
uses `<method>` and `params`. The complete `{ok,data,...}` result is retained in
RPC `payload`. HTTP returns that complete result directly.

messageBridge can also send the usual envelope:

```json
{"method":"POST","body":"{\"idempotencyKey\":\"message-uuid\"}"}
```

Its target path is `/gateway/data.resolve` in this example. Both existing inline
write and OSS import operations now accept the same bounded envelope. Only POST
is accepted; extra envelope fields and malformed bodies are rejected.

`data.capabilities` takes `{}`. Its `data` includes:

| Field | Meaning |
|---|---|
| `protocol` | `data-records/1` |
| `methods` | Supported gateway methods |
| `maxInlineBytes` | Conservative browser inline limit; at most 256 KiB |
| `maxChunkBytes` | 256 KiB of decoded bytes per request / response |
| `maxUploadBytes` | Current `data.maxImportBytes`; default 1 GiB, cap 5 GiB |
| `maxImportBytes` | Existing OSS import limit |
| `quotaBytes` | Profile blob quota; default 1 GiB, not free space |
| `maxPendingUploads` | 32 incomplete chunked sessions per profile |
| `maxListLimit` | 50 records |
| `scope` | `client` for remote callers |
| `ossImportAvailable` | Whether the OSS import service was initialized |

The existing write endpoint keeps its configured inline limit. Browser clients
should use the conservative discovery value and account for any smaller
platform Relay frame limit. The daemon cannot discover a platform proxy limit.

Gateway tokens represent the local owner. API-key and Relay callers can read
only objects with exactly their authenticated client label, including callers
using historical `default` or `local` labels. Client-supplied scope is rejected.
A second browser using the same connection identity sees the same history.
Different API keys do not implicitly share history.

New read results and Relay inline-write results omit `blobPath`. The displayed
metadata, including `clientLabel`, remains available. Nested metadata numbers
are not converted through floating-point values. Legacy local `/data` endpoints
retain their response contract. Generic `/data` reads remain blocked over Relay;
use the bounded methods below.

## Text and immutable record metadata

Use `data.write` for UTF-8 text or small binary files:

```json
{
  "contentBase64":"aGVsbG8=",
  "name":"record.txt",
  "mime":"text/plain; charset=utf-8",
  "source":"harness-records",
  "tags":["harness-records"],
  "idempotencyKey":"message-uuid",
  "meta":{"recordSchemaVersion":1,"clientMessageId":"message-uuid","kind":"text"}
}
```

The record picker uses `meta.kind` to distinguish messages from attachments. Use
`kind:file` and the original name for attachments. A mixed text/files send uses
one independent key per record; optional `batchId` and `batchIndex` preserve
presentation grouping. Filters and tags do not confer authorization.

HTTP 201 with `ok:true` and `data.id` means saved. Keep the original payload and
key for retries. Existing inline idempotency compares content SHA-256, not all
metadata fields. Do not mutate a retry's metadata. A deliberate repeated send
uses a new key and creates a new record even when the physical blob is deduped.

## History and content

| Method | Parameters | `data` result |
|---|---|---|
| `data.list` | Optional `source,type,from,to,query,tags,cursor,limit` | `{items,nextCursor}` |
| `data.get` | `{id}` | Full display metadata, no internal pathname |
| `data.content` | `{id,offset?,limit?}` | Bounded Base64 content range |
| `data.resolve` | `{idempotencyKey}` | `{object,upload,import}`, each nullable |

`data.list` trims `query` and treats a blank value as no search. It matches
literal substrings, ignoring case, before pagination within the caller's scope.
Text messages (`meta.kind: "text"`) match title or full body, even beyond the
preview. Images and files match title or filename only, including UTF-8 file
attachments. Without a kind, only unnamed plain text is searched as a message.
Tags and notes are excluded from keyword matching. Reset the cursor on changes.

List defaults to 50 records. Requests above 50 return at most 50 per page. Pages can end earlier near 2 MiB. Continue with `nextCursor` and the same filters.

Context filenames over 255 UTF-8 bytes are shortened at a character boundary with a hash suffix. Ordinary extensions are retained. The original name becomes the title when none was supplied. Private records retain the full name.
Order is descending `(createdAt,id)`. Keep filters and limit unchanged with a
cursor. An invalid or deleted cursor returns `YOOOCLAW_DATA_INVALID_PARAMS`;
reload the first page instead of treating it as an empty history. The existing
index is read in full; pagination bounds the response, not index-read cost.

`preview` is a bounded text preview, not the full message. Read `data.content`
to recover the entire UTF-8 text or attachment. The response is:

```json
{
  "ok":true,
  "data":{
    "id":"object-uuid","sha256":"<64 lowercase hex>","sizeBytes":400000,
    "offset":0,"nextOffset":262144,"eof":false,"contentBase64":"..."
  }
}
```

Continue at `nextOffset` until `eof`. The default / maximum limit is 256 KiB.
An empty file returns `eof:true` and an empty Base64 string at offset zero.
Negative offsets, offsets beyond the object, and oversized limits are rejected.
Ranges return unchanged bytes, including invalid UTF-8. Verify final size and
SHA-256 in the browser. Retries of a range are safe because objects are immutable.

For a large download, write each decoded chunk to a browser-supported file sink
rather than accumulating the whole object in RAM. Browser and WebView support
for such sinks is a frontend concern; bounded RPC transport does not guarantee
that every host can save a multi-GiB file. A small supported image may be decoded
for preview; HTML/SVG/scripts must not be executed as page content.

## Share a saved record

Look for `data.share` in `data.capabilities.methods`. Use the connection that
returned the record from `data.list` with `source: "harness-records"`. Send one
`POST /gateway/data.share` per item. A messageBridge request uses the path
`gateway/data.share` and a single JSON encoding of the following payload.

```json
{
  "requestId": "550e8400-e29b-41d4-a716-000000000501",
  "dataId": "634aa672-4d93-44fa-86bc-01fa4f389db3",
  "shareScope": "members",
  "shareTo": ["mem_001a279af1d70e87fbb057fb9d1f3b4f5"]
}
```

Use the opaque record ID from `items[].id`. For `members`, send 1–100 member
IDs. For `organization`, omit `shareTo`. The daemon resolves the record and
account locally. Paths, credentials, content and `all` are invalid here.

- Text records send the full nonblank UTF-8 body. Success
  returns `requestId`, `category: "text"`, `status: "completed"`, `assetId`
  and `createdAt`.
- Images and attachments, including named `.txt` files, use the background
  upload workflow for nonempty files. Only `requestId` and `status` are returned.
  Poll `GET /pixiu/app/v1/share-tasks/{requestId}` until `completed` or `failed`.
  A successful file task supplies `asset_id`.

Pixiu can limit file bytes and UTF-8 text bytes separately. Both are uncapped
by default. A configured size rejection returns `SHARE_REJECTED`. Record import
and local storage quotas are separate.

Sharing leaves the original record in place. Check `ok` even on HTTP 200.
A business failure carries `error.code` in the Gateway format. Retry an
uncertain result with the same UUID and inputs. An intentional new share
needs a new UUID. On `REQUEST_CONFLICT`, check the original request before
sending again.

## Chunked upload

| Method | Parameters | Meaning |
|---|---|---|
| `data.upload.begin` | Metadata + required `idempotencyKey,sizeBytes,sha256` | Persist an immutable upload intent |
| `data.upload.chunk` | `{uploadId,offset,contentBase64}` | Persist bytes at the next offset |
| `data.upload.status` | `{uploadId}` | Recover durable offset and completion |
| `data.upload.commit` | `{uploadId}` | Verify size / SHA-256 and commit object |
| `data.upload.abort` | `{uploadId}` | Abandon incomplete upload and remove staging |

Compute SHA-256 over the original file with bounded memory before begin. There
is no extension or MIME allowlist. Zero-byte files are supported. Begin accepts
at most 128 KiB of decoded JSON metadata; existing metadata field limits apply.

All methods return HTTP 200 and `data:UploadStatus`:

```json
{
  "uploadId":"<64 lowercase hex>","state":"uploading",
  "offset":0,"sizeBytes":400000,"sha256":"<64 lowercase hex>",
  "updatedAt":"2026-11-02T08:00:00Z"
}
```

The completed state is `succeeded`, with `objectId`. `aborted` is terminal. A
200 from begin/chunk is **not** a saved record. Only successful commit/status
with `succeeded` and `objectId` proves object publication.

Send chunks sequentially at the returned offset. Each chunk is 1–262144 bytes.
A repeated or partially overlapping chunk must match existing bytes; a changed
prefix returns 409. Gaps and declared-size overruns are rejected. Chunk bytes
are fsynced before acknowledgement. After a lost response, query status and
resume from its offset. Restarted daemons derive offset from the private part
file, including an unacknowledged partial write.

Begin with the same key and immutable metadata returns the same session. Changed
metadata, hash or size returns 409. Commit repeats return the same object ID.
If the object was committed before the completion journal was written, status
or commit reconciles the store's internal idempotency key without a second object.
Saved objects cannot be aborted or deleted through the upload interface.

Commit is synchronous and hashes/copies the staging file with bounded memory.
A large commit can outlive a Relay timeout. Display “confirming save”, then query
status; do not issue a new begin/key. Re-selecting a file after browser restart
must verify its original size and hash before resuming.

### Ownership, resources and cleanup

- Sessions bind the client label and the same credential/environment identity
  used by OSS import. Credential rotation rejects continued session access.
- The upload lock serializes sessions within a profile. Commit acquires the
  existing store lock next. No background retry or new worker is introduced.
- A maximum of 32 pending sessions and their declared byte reservations bound
  staging. Begin checks stored bytes plus pending upload reservations against
  profile quota. Disk reserve checks allow for staging and commit copy.
- Existing OSS imports retain their separate pending-job reservations. Final
  object publication always uses the common store quota enforcement. A later
  competing write can still cause commit to fail with a quota error.
- Private journals and parts live under `<profile>/data/uploads/`. Ordinary
  data GC does not remove in-flight uploads. Successful/aborted operations remove
  staging; small terminal receipts remain for idempotency.
- There is no automatic expiry or hidden cleanup worker. A client must retain
  upload IDs/keys and explicitly abort abandoned sessions. An administrator may
  inspect private state for sessions whose credentials have been revoked.
- In-flight HTTP calls participate in daemon activity protection. Idle partial
  uploads survive daemon restart and do not prevent updates indefinitely.

## Resolving unknown outcomes

Call `data.resolve` with the original idempotency key. `object` covers inline
writes, `upload` covers chunked sessions, and `import` covers existing OSS jobs.
For an upload/import success, use its `objectId` with `data.get`/`data.content`.
No signed URL or private journal content is returned. Different callers cannot
resolve each other's keys. Use one transport and a unique key per send intent;
do not switch transports automatically with the same key.

All-null means “not found now”, not proof that an in-flight request failed. An
explicit retry uses the same immutable request/key. Upload and import failures
have different recovery operations: resume/commit or abort an upload; invoke
`data.import.retry` for a failed OSS job. Do not create duplicate objects while
recovering a lost receipt.

## Errors and verification

Existing `DATA_*` errors retain their HTTP status. New errors include:

| Code suffix | HTTP | Client action |
|---|---|---|
| `UPLOAD_BUSY` | 429 | Stop creating sessions; finish/abort existing ones |
| `UPLOAD_UNAVAILABLE` | 503 | Re-establish the original authorized identity |
| `UPLOAD_CORRUPT` | 500 | Stop; request operator diagnosis |
| `RECORD_CONFLICT` | 409 | Refresh Context or verify the upload before retrying |
| `INTEGRITY_MISMATCH` | 500 | Preserve failed intent; do not mark saved |
| `IDEMPOTENCY_CONFLICT` | 409 | Do not silently replace the original request |
| `QUOTA_EXCEEDED` / `TOO_LARGE` | 413 | Explain the limit; keep the draft |

Tests cover Unicode text, arbitrary binary round trips through the actual
WebSocket dispatcher, both RPC and HTTP envelopes, pagination, scope isolation,
credential changes, bad envelopes, offsets, chunk conflicts, quota/pending
limits, concurrent retries, zero-byte files, interrupted uploads and the
commit-before-receipt crash window. All fixtures use temporary directories and
fake services; no production model, platform account or real OSS was invoked.

This establishes the CLI protocol contract. Actual platform Relay frame limits,
mobile file picking/preview/download, and GiB-scale throughput still require
frontend and authorized environment integration acceptance.
