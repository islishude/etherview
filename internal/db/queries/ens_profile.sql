-- name: ReadENSKnownName :one
SELECT ens_name_known(p.source_id,@name::text)::boolean FROM ens_effective_policies p
WHERE p.target_chain_id= @chain_id AND p.policy_digest= @policy_digest;

-- name: ReadENSProfilePublications :many
SELECT e.id,e.direction,e.state,e.address,o.resolver,e.valid_until,o.profile_data,o.block_hash,b.number
FROM (VALUES ('forward'),('profile')) AS requested(direction)
JOIN LATERAL (
    SELECT publication.* FROM ens_effective_publications publication
    WHERE publication.target_chain_id = @chain_id AND publication.policy_digest = @policy_digest
      AND publication.direction=requested.direction AND publication.lookup_key = @name
    ORDER BY publication.id DESC LIMIT 1
) e ON TRUE
JOIN ens_sync_publications pub ON pub.id=e.selected_publication_id
JOIN ens_sync_observations o ON o.id=pub.observation_id
JOIN ens_sync_blocks b ON b.source_id=o.source_id AND b.hash=o.block_hash
WHERE ens_effective_publication_current(e.id);
