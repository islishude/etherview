-- name: EventsWriteStatusSnapshot :exec
INSERT INTO sync_runtime_status (
			writer_term, indexed_hash, chain_id, latest_number, indexed_number, highest_covered_number,
			backfill_complete, ready,
			last_poll_at, last_error_code, updated_at
		) VALUES (sqlc.arg(writer_term), sqlc.narg(indexed_hash),sqlc.arg('chain_id')::numeric, sqlc.narg('latest_number')::numeric, sqlc.narg('indexed_number')::numeric, sqlc.narg('highest_covered_number')::numeric, sqlc.arg('backfill_complete'), sqlc.arg('ready'), sqlc.arg('last_poll_at'), sqlc.arg('last_error_code'), clock_timestamp())
		ON CONFLICT (chain_id) DO UPDATE SET
			writer_term = EXCLUDED.writer_term, indexed_hash = EXCLUDED.indexed_hash,
			latest_number = EXCLUDED.latest_number,
			indexed_number = EXCLUDED.indexed_number,
			highest_covered_number = EXCLUDED.highest_covered_number,
			backfill_complete = EXCLUDED.backfill_complete,
			ready = EXCLUDED.ready,
			last_poll_at = EXCLUDED.last_poll_at,
			last_error_code = EXCLUDED.last_error_code,
			updated_at = clock_timestamp();

-- name: EventsWriteStatusEvent :one
INSERT INTO runtime_events (chain_id, event_type, payload)
		VALUES (sqlc.arg('chain_id')::numeric, 'status', sqlc.arg('payload')::jsonb)
		RETURNING id, created_at;

-- name: EventsWriteStatusPrune :exec
DELETE FROM runtime_events
		WHERE chain_id = sqlc.arg('chain_id')::numeric
		  AND id < COALESCE((
			SELECT id
			FROM runtime_events
			WHERE chain_id = sqlc.arg('chain_id')::numeric
			ORDER BY id DESC
			OFFSET sqlc.arg('offset') LIMIT 1
			  ), 0);
