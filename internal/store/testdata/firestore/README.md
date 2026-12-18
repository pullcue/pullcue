# Firestore response bodies

Bodies returned by the Firestore emulator in the Cloud SDK image
`596.0.0-emulators`, saved unchanged for tests that serve canned responses.
The project is `testdata` and the database `(default)`. Each file is the
body of one answer:

| File | Request | HTTP status |
|---|---|---|
| `get_document.json` | `GET` of a document with `value`, `write` and `expires` | 200 |
| `get_not_found.json` | `GET` of a missing document | 404 |
| `batch_get_found.json` | `:batchGet` of one document with `value`, `write` and `expires` | 200 |
| `batch_get_missing.json` | `:batchGet` of one missing document | 200 |
| `commit.json` | `:commit` of one `update` write | 200 |
| `commit_delete.json` | `:commit` of one `delete` write. Its write result has no `updateTime` | 200 |
| `commit_already_exists.json` | `:commit` with `currentDocument.exists=false` on an existing document | 409 |
| `commit_failed_precondition.json` | `:commit` with a `currentDocument.updateTime` that differs. A missing document gives the same status | 400 |
| `commit_aborted.json` | One of 50 concurrent `:commit`s with the same `currentDocument.updateTime` | 409 |
| `commit_too_large.json` | `:commit` of a 1,100 KB string field | 400 |
| `commit_datastore_mode.json` | `:commit` to an emulator started with `--database-mode=datastore-mode` | 400 |
| `query_two.json` | `:runQuery` on a `__name__` range that holds two documents | 200 |
| `query_empty.json` | `:runQuery` on a `__name__` range that holds none | 200 |

`ALREADY_EXISTS` and `ABORTED` share HTTP status 409, so a reader tells them
apart by the `status` field.
