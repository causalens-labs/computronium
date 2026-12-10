-- +goose Up
-- The default max_buckets went from 100 to 10000: a worker's artifacts and cache groups take a bucket per thread and ran
-- out. Groups still on the old default get the new one; groups set to anything else keep their value.
UPDATE bucket_groups SET max_buckets = 10000 WHERE max_buckets = 100;

-- +goose Down
SELECT 1;
