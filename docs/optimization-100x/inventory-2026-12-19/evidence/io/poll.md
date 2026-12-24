| 场景 | 条目数 | 样本 | `body_bytes` | `content_reads` | `file_read_calls` | `read_bytes` | `file_writes` | `write_bytes` | `file_sync` | `dir_sync` | `renames` | `lstat` | `fstat` | `openat` | `bulk_calls` | `bulk_entries` |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| `poll.open` | 10,000 | 1 | 3,949,428 | 3 | 35 → 6 | 3,950,486 → 3,950,508 | 0 | 0 | 0 | 0 | 0 | 5 → 6 | 6 | 0 | 2 | 1 |
| `poll.stable` | 10,000 | 1 | 3,949,428 → 0 | 3 → 2 | 35 → 4 | 3,950,486 → 3,278 | 0 | 0 | 0 | 0 | 0 | 5 | 6 | 0 | 2 | 1 |
