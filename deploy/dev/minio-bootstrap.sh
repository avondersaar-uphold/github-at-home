#!/bin/sh
# One-shot init job: create the buckets the service expects, set policies.
# Idempotent — safe to re-run on every dev-up.

set -e

mc alias set local http://minio:9000 minioadmin minioadmin

# Buckets mirror the prod S3 layout: blobs (git pack objects), journal
# (ref-update log), attachments (PR attachments), logs (workflow run logs).
for bucket in gah-blobs gah-journal gah-attachments gah-logs; do
    mc mb --ignore-existing "local/${bucket}"
done

echo "minio buckets ready"
