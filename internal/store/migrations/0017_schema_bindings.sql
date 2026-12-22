-- Fresh-database baseline: schema bindings.
-- Cross-domain views and schema bindings follow all domain objects.

-- Views

CREATE VIEW canonical_abi_decodings AS
SELECT f.* FROM abi_decodings f
JOIN canonical_blocks c ON c.chain_id=f.chain_id AND c.number=f.block_number AND c.block_hash=f.block_hash;

CREATE VIEW canonical_contract_abis AS
SELECT f.* FROM contract_abis f
JOIN canonical_blocks c ON c.chain_id=f.chain_id AND c.number=f.block_number AND c.block_hash=f.block_hash;

CREATE VIEW canonical_diamond_cut_events AS
SELECT f.* FROM diamond_cut_events f
JOIN canonical_blocks c ON c.chain_id=f.chain_id AND c.number=f.block_number AND c.block_hash=f.block_hash;

CREATE VIEW canonical_eip7702_authorizations AS
SELECT f.* FROM eip7702_authorizations f
JOIN canonical_blocks c ON c.chain_id=f.chain_id AND c.number=f.block_number AND c.block_hash=f.block_hash;

CREATE VIEW canonical_derived_verification_attempts AS
SELECT f.* FROM derived_verification_attempts f
JOIN canonical_blocks c ON c.chain_id=f.chain_id AND c.number=f.block_number AND c.block_hash=f.block_hash;

CREATE VIEW canonical_contract_code_observations AS
SELECT f.* FROM contract_code_observations f
JOIN canonical_blocks c ON c.chain_id=f.chain_id AND c.number=f.block_number AND c.block_hash=f.block_hash;

CREATE VIEW canonical_token_events AS
SELECT f.* FROM token_events f
JOIN canonical_blocks c ON c.chain_id=f.chain_id AND c.number=f.block_number AND c.block_hash=f.block_hash;

-- Execution facts are immutable across branch switches. Resolve membership
-- from the same selected position as the rest of the read snapshot.
CREATE VIEW canonical_normalized_traces AS
SELECT f.* FROM normalized_traces f
JOIN canonical_blocks c ON c.chain_id=f.chain_id AND c.number=f.block_number AND c.block_hash=f.block_hash;

CREATE VIEW canonical_transaction_state_changes AS
SELECT f.* FROM transaction_state_changes f
JOIN canonical_blocks c ON c.chain_id=f.chain_id AND c.number=f.block_number AND c.block_hash=f.block_hash;

CREATE VIEW canonical_transaction_execution_code_resolutions AS
SELECT f.* FROM transaction_execution_code_resolutions f
JOIN canonical_blocks c ON c.chain_id=f.chain_id AND c.number=f.block_number AND c.block_hash=f.block_hash;

CREATE VIEW canonical_transaction_effective_execution_identities AS
SELECT f.* FROM transaction_effective_execution_identities f
JOIN canonical_blocks c ON c.chain_id=f.chain_id AND c.number=f.block_number AND c.block_hash=f.block_hash;


CREATE VIEW current_block_stage_results AS
 SELECT result.chain_id,
    result.block_number,
    result.block_hash,
    result.stage,
    result.stage_version,
    result.state,
    result.details,
    result.last_error,
    result.completed_at,
    result.durable_job_id,
    result.job_generation
   FROM (block_stage_results result
     JOIN durable_jobs job ON (((job.id = result.durable_job_id) AND (job.chain_id = result.chain_id) AND (job.kind = 'enrichment'::text) AND (job.stage = result.stage) AND (job.stage_version = result.stage_version) AND ((job.payload ->> 'block_hash'::text) = ('0x'::text || encode(result.block_hash, 'hex'::text))) AND ((job.payload ->> 'block_number'::text) = (result.block_number)::text))))
  -- Hash-addressed orphan details retain the last closed lifetime. A
  -- selected position always takes precedence, including A -> B -> A.
  WHERE job.block_attachment=COALESCE(
      (SELECT CASE WHEN slot.bundle_revision=job.bundle_revision THEN slot.attachment ELSE 0 END
       FROM canonical_blocks slot WHERE slot.chain_id=result.chain_id
        AND slot.number=result.block_number AND slot.block_hash=result.block_hash),
      (SELECT history.attached_seq FROM canonical_attachments history
        JOIN core_bundle_seals seal ON seal.chain_id=history.chain_id
          AND seal.block_hash=history.block_hash AND seal.revision=job.bundle_revision
        WHERE history.chain_id=result.chain_id AND history.number=result.block_number
          AND history.block_hash=result.block_hash AND history.detached_seq IS NOT NULL
        ORDER BY history.attached_seq DESC LIMIT 1))
    AND ((result.durable_job_id IS NOT NULL) AND (result.job_generation IS NOT NULL) AND (job.status = ANY (ARRAY['succeeded'::text, 'failed'::text])) AND (job.claimed_generation = result.job_generation) AND (job.completed_generation = result.job_generation) AND (job.requested_generation = result.job_generation) AND (job.leased_generation IS NULL) AND (job.leased_by IS NULL) AND (job.lease_token IS NULL) AND (job.lease_expires_at IS NULL) AND (job.result IS NOT NULL) AND ((job.result ->> 'state'::text) = result.state) AND (COALESCE((result.details ->> 'outcome'::text), ''::text) <> 'stale_canonical_skipped'::text) AND (NOT (EXISTS ( SELECT 1
           FROM transactional_outbox pending_attach
          WHERE ((pending_attach.chain_id = result.chain_id) AND (pending_attach.topic = 'core.block.canonical'::text) AND (pending_attach.message_key = ('0x'::text || encode(result.block_hash, 'hex'::text))) AND (pending_attach.published_at IS NULL))))) AND (((job.status = 'succeeded'::text) AND (result.state = 'complete'::text) AND (EXISTS ( SELECT 1
           FROM block_journals journal
          WHERE ((journal.chain_id = result.chain_id) AND (journal.block_hash = result.block_hash) AND (journal.stage = ((result.stage || '@'::text) || (result.stage_version)::text)) AND (journal.sequence = (1)::numeric) AND (journal.durable_job_id = result.durable_job_id) AND (journal.job_generation = result.job_generation))))) OR ((job.status = 'failed'::text) AND (result.state = ANY (ARRAY['failed'::text, 'unavailable'::text])))) AND (COALESCE((job.result -> 'details'::text), '{}'::jsonb) = result.details) AND (NOT ((job.result ->> 'error'::text) IS DISTINCT FROM result.last_error)));

-- One predicate for publication, dependency withdrawal and wake-up.
CREATE VIEW effective_balance_state_diffs AS
SELECT d.chain_id,d.block_number,d.block_hash,d.durable_job_id,d.job_generation
FROM current_block_stage_results d
JOIN durable_stage_publications l ON l.job_id=d.durable_job_id AND l.job_generation=d.job_generation
 AND l.chain_id=d.chain_id AND l.block_number=d.block_number AND l.block_hash=d.block_hash
 AND l.stage=d.stage AND l.stage_version=d.stage_version AND l.state=d.state AND l.details=d.details
WHERE d.stage='state_diff' AND d.stage_version=3 AND d.state='complete' AND d.details->>'outcome'='complete';

-- A failed or in-flight refresh cannot displace a previously proven balance.
-- The original job still owns the exact block, but the ledger and journal
-- identify its serving generation independently of the latest attempt.
CREATE VIEW effective_native_balances AS
SELECT p.chain_id,p.block_number,p.block_hash,l.stage,l.stage_version,l.state,l.details,
       l.last_error,l.committed_at AS completed_at,l.job_id AS durable_job_id,l.job_generation
FROM native_balance_publications p
JOIN canonical_blocks c ON c.chain_id=p.chain_id AND c.number=p.block_number AND c.block_hash=p.block_hash
JOIN durable_jobs j ON j.id=p.job_id AND j.chain_id=p.chain_id AND j.kind='enrichment'
  AND j.stage='native_balance' AND j.stage_version=2
  AND j.payload->>'block_hash'='0x'||encode(p.block_hash,'hex')
  AND j.payload->>'block_number'=p.block_number::text
JOIN durable_stage_publications l ON l.job_id=p.job_id AND l.job_generation=p.published_generation
  AND l.chain_id=p.chain_id AND l.block_number=p.block_number AND l.block_hash=p.block_hash
  AND l.stage=j.stage AND l.stage_version=j.stage_version AND l.state='complete'
  AND l.details->>'outcome'='indexed' AND l.details->>'source'=p.source
  AND l.details->>'addresses'=p.address_count::text
  AND l.details->>'state_diff_job_id' IS NOT DISTINCT FROM p.state_diff_job_id::text
  AND l.details->>'state_diff_generation' IS NOT DISTINCT FROM p.state_diff_generation::text
JOIN block_journals b ON b.chain_id=p.chain_id AND b.block_hash=p.block_hash AND b.canonical
  AND b.stage='native_balance@2' AND b.sequence=1 AND b.durable_job_id=p.job_id
  AND b.job_generation=p.published_generation
WHERE NOT EXISTS (SELECT 1 FROM transactional_outbox a WHERE a.chain_id=p.chain_id
    AND a.topic='core.block.canonical' AND a.message_key=j.payload->>'block_hash' AND a.published_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM native_balance_conflicts x WHERE x.chain_id=p.chain_id
    AND x.block_number=p.block_number AND x.block_hash=p.block_hash)
  AND (p.source<>'state_diff' OR EXISTS (
      SELECT 1 FROM effective_balance_state_diffs d
      WHERE d.chain_id=p.chain_id AND d.block_number=p.block_number AND d.block_hash=p.block_hash
        AND d.durable_job_id=p.state_diff_job_id AND d.job_generation=p.state_diff_generation));

CREATE VIEW published_block_stage_results AS
SELECT * FROM current_block_stage_results WHERE stage<>'native_balance'
UNION ALL SELECT * FROM effective_native_balances;

-- Only the active Trace publication can supply a factory scan or its
-- provenance. The caller checks canonicality separately for orphan history.
CREATE VIEW published_creation_traces AS
SELECT t.chain_id,t.block_number,t.block_hash,t.transaction_index,t.transaction_hash,
       t.trace_path,t.call_type,t.from_address,t.created_address,t.input,t.reverted,
       EXISTS (SELECT FROM canonical_blocks c WHERE c.chain_id=t.chain_id
               AND c.number=t.block_number AND c.block_hash=t.block_hash) AS canonical,
       p.durable_job_id AS trace_job,p.job_generation AS trace_generation
FROM normalized_traces t
JOIN current_block_stage_results p
  ON p.chain_id=t.chain_id AND p.block_number=t.block_number AND p.block_hash=t.block_hash
 AND p.stage='trace' AND p.stage_version=4 AND p.state='complete'
WHERE t.depth>0 AND t.call_type IN ('CREATE','CREATE2');

-- An artifact survives loss of its address binding. Check the immutable
-- job's compact pins against this snapshot, including creation evidence
-- that arrived after compilation. A later observation of identical bytes
-- is harmless, but another successful creation starts a new deployment.
CREATE FUNCTION verification_deployment_at(publication_id uuid, at_height numeric)
RETURNS boolean LANGUAGE sql STABLE STRICT SET search_path FROM CURRENT AS $$
SELECT EXISTS (
    SELECT FROM verification_jobs job
    JOIN canonical_blocks code
      ON code.chain_id=job.chain_id AND code.block_hash=job.block_hash
     AND code.attachment=(job.request #>> '{target,attachment}')::bigint
     AND code.bundle_revision=(job.request #>> '{target,bundle_revision}')::bigint
    LEFT JOIN canonical_blocks origin
      ON origin.chain_id=job.chain_id
     AND origin.block_hash=decode(substr(job.request #>> '{target,origin,block_hash}',3),'hex')
     AND origin.attachment=(job.request #>> '{target,origin,attachment}')::bigint
     AND origin.bundle_revision=(job.request #>> '{target,origin,bundle_revision}')::bigint
    WHERE job.id=publication_id
      AND (job.request #> '{target,origin}' IS NULL OR origin.number IS NOT NULL)
      AND (job.request #> '{target,origin,trace_job}' IS NULL OR EXISTS (
          SELECT FROM current_block_stage_results p
          WHERE p.chain_id=origin.chain_id AND p.block_number=origin.number AND p.block_hash=origin.block_hash
            AND p.stage='trace' AND p.stage_version=4 AND p.state='complete'
            AND p.durable_job_id=(job.request #>> '{target,origin,trace_job}')::bigint
            AND p.job_generation=(job.request #>> '{target,origin,trace_generation}')::bigint
      ))
      AND NOT EXISTS (
          SELECT FROM contract_code_observations o
          JOIN canonical_blocks c ON c.chain_id=o.chain_id AND c.number=o.block_number AND c.block_hash=o.block_hash
          WHERE o.chain_id=job.chain_id AND o.address=job.address
            AND o.block_number>coalesce(origin.number,code.number) AND o.block_number<=at_height
            AND o.code_hash<>job.code_hash
      )
      AND NOT EXISTS (
          SELECT FROM receipts r
          JOIN canonical_blocks c ON c.chain_id=r.chain_id AND c.number=r.block_number AND c.block_hash=r.block_hash
          WHERE r.chain_id=job.chain_id AND lower(r.raw->>'contractAddress')='0x'||encode(job.address,'hex')
            AND r.raw->>'status' IS DISTINCT FROM '0x0'
            AND r.block_number>=coalesce(origin.number,code.number) AND r.block_number<=at_height
            AND (r.block_number>coalesce(origin.number,code.number) OR
                 r.tx_index>(job.request #>> '{target,origin,transaction_index}')::bigint)
      )
      AND NOT EXISTS (
          SELECT FROM canonical_normalized_traces t
          JOIN canonical_blocks c ON c.chain_id=t.chain_id AND c.number=t.block_number AND c.block_hash=t.block_hash
          WHERE t.chain_id=job.chain_id AND t.created_address=job.address
            AND NOT t.reverted AND t.depth>0 AND t.call_type IN ('CREATE','CREATE2')
            AND t.block_number>=coalesce(origin.number,code.number) AND t.block_number<=at_height
            AND (t.block_number>coalesce(origin.number,code.number) OR
                 (t.transaction_index, string_to_array(t.trace_path,'.')::bigint[]) >
                 ((job.request #>> '{target,origin,transaction_index}')::bigint,
                  string_to_array(coalesce(job.request #>> '{target,origin,trace_path}',''),'.')::bigint[]))
      )
);
$$;

-- A block-end slot is not a transaction route. Only a fixed clone can
-- identify the implementation independently of the execution history.
CREATE VIEW published_abi_proxies AS
SELECT o.chain_id, o.proxy_address, o.proxy_code_hash, o.block_number,
       o.proxy_kind, o.implementation_address, o.implementation_code_hash,
       o.proxy_pattern='clone' AND o.evidence_state='exact' AS fixed_implementation,
       g.id AS generation_id
FROM proxy_observations o
JOIN canonical_blocks c ON c.chain_id=o.chain_id AND c.number=o.block_number AND c.block_hash=o.block_hash
JOIN proxy_observation_generations g
  ON g.chain_id=o.chain_id AND g.proxy_address=o.proxy_address
 AND g.observation_block_hash=o.block_hash AND g.observation_stage_version=o.stage_version
JOIN current_block_stage_results p
  ON p.chain_id=o.chain_id AND p.block_number=o.block_number AND p.block_hash=o.block_hash
 AND p.stage='proxy' AND p.stage_version=o.stage_version AND p.state='complete'
 AND p.durable_job_id=g.durable_job_id AND p.job_generation=g.job_generation
WHERE o.stage_version=2 AND o.confidence IN ('verified','high')
  AND o.implementation_address IS NOT NULL AND o.implementation_code_hash IS NOT NULL;

-- Apply the same rule as DelegateRoute to the root of each transaction.
-- A transformed input or unresolved child invalidates the entire group.
CREATE VIEW published_root_delegates AS
SELECT root.chain_id, root.block_number, root.block_hash, root.transaction_index,
       root.transaction_hash, root.execution_address AS context_address,
       root.execution_code_hash AS context_code_hash,
       any_value(child.execution_address)::bytea AS implementation_address,
       any_value(child.execution_code_hash)::bytea AS implementation_code_hash
FROM canonical_normalized_traces root
JOIN normalized_traces child
  USING (chain_id,block_number,block_hash,transaction_index,transaction_hash)
JOIN current_block_stage_results p
  ON p.chain_id=root.chain_id AND p.block_number=root.block_number AND p.block_hash=root.block_hash
 AND p.stage='trace' AND p.stage_version=4 AND p.state='complete'
WHERE root.trace_path='' AND child.parent_path=''
  AND child.call_type='DELEGATECALL' AND NOT child.reverted AND child.to_address=root.execution_address
GROUP BY root.chain_id,root.block_number,root.block_hash,root.transaction_index,
         root.transaction_hash,root.execution_address,root.execution_code_hash
HAVING bool_and(child.input IS NOT DISTINCT FROM root.input
                AND child.execution_address IS NOT NULL AND child.execution_code_hash IS NOT NULL)
   AND count(DISTINCT (child.execution_address,child.execution_code_hash))=1;

-- A proxy can change implementation between two logs in one transaction.
-- Keep the execution hash with its frame for both ABI publication and reads.
CREATE VIEW published_trace_log_attributions AS
SELECT a.chain_id, a.block_number, a.block_hash, a.transaction_hash,
       a.log_index, a.trace_path, a.execution_address, frame.execution_code_hash
FROM trace_log_attributions a
JOIN canonical_normalized_traces frame
  USING (chain_id, block_number, block_hash, transaction_hash, trace_path)
JOIN current_block_stage_results publication
  USING (chain_id, block_number, block_hash)
WHERE publication.stage='trace' AND publication.stage_version=4
  AND publication.state='complete';

CREATE VIEW canonical_diamond_selector_intervals AS
 WITH ordered AS (
         SELECT event.chain_id,
            event.diamond_address,
            change.selector,
            change.facet_address,
            change.action,
            event.block_number AS valid_from_block_number,
            event.block_hash AS valid_from_block_hash,
            event.transaction_index AS valid_from_transaction_index,
            event.log_index AS valid_from_log_index,
            change.cut_index AS valid_from_cut_index,
            change.selector_index AS valid_from_selector_index,
            lead(event.block_number) OVER route AS valid_to_block_number,
            lead(event.block_hash) OVER route AS valid_to_block_hash,
            lead(event.transaction_index) OVER route AS valid_to_transaction_index,
            lead(event.log_index) OVER route AS valid_to_log_index,
            lead(change.cut_index) OVER route AS valid_to_cut_index,
            lead(change.selector_index) OVER route AS valid_to_selector_index
           FROM (((diamond_cut_events event
             JOIN diamond_selector_changes change ON (((change.chain_id = event.chain_id) AND (change.block_hash = event.block_hash) AND (change.log_index = event.log_index) AND (change.stage_version = event.stage_version))))
             JOIN canonical_blocks canonical ON (((canonical.chain_id = event.chain_id) AND (canonical.number = event.block_number) AND (canonical.block_hash = event.block_hash))))
             JOIN current_block_stage_results published ON (((published.chain_id = event.chain_id) AND (published.block_number = event.block_number) AND (published.block_hash = event.block_hash) AND (published.stage = 'proxy'::text) AND (published.stage_version = event.stage_version) AND (published.state = 'complete'::text))))
          WHERE event.stage_version = 2
          WINDOW route AS (PARTITION BY event.chain_id, event.diamond_address, change.selector ORDER BY event.block_number, event.transaction_index, event.log_index, change.cut_index, change.selector_index)
        )
 SELECT chain_id,
    diamond_address,
    selector,
    facet_address,
    valid_from_block_number,
    valid_from_block_hash,
    valid_from_transaction_index,
    valid_from_log_index,
    valid_from_cut_index,
    valid_from_selector_index,
    valid_to_block_number,
    valid_to_block_hash,
    valid_to_transaction_index,
    valid_to_log_index,
    valid_to_cut_index,
    valid_to_selector_index
   FROM ordered
  WHERE (action <> 2);

CREATE VIEW published_diamond_loupe_snapshots AS
 SELECT snapshot.id,
    snapshot.chain_id,
    snapshot.diamond_address,
    snapshot.block_number,
    snapshot.block_hash,
    snapshot.stage_version,
    snapshot.detection_state,
    snapshot.completeness,
    snapshot.validation,
    snapshot.standard_diamond_cut,
    snapshot.standard_diamond_cut_facet,
    snapshot.loupe_interface_reported,
    snapshot.truncated,
    snapshot.truncation_reason,
    snapshot.warnings,
    snapshot.durable_job_id,
    snapshot.job_generation,
    snapshot.observed_at
   FROM (diamond_loupe_snapshots snapshot
     JOIN current_block_stage_results published ON (((published.chain_id = snapshot.chain_id) AND (published.block_number = snapshot.block_number) AND (published.block_hash = snapshot.block_hash) AND (published.stage = 'proxy'::text) AND (published.stage_version = snapshot.stage_version) AND (published.state = 'complete'::text) AND (published.durable_job_id = snapshot.durable_job_id) AND (published.job_generation = snapshot.job_generation))))
   JOIN canonical_blocks c ON c.chain_id=snapshot.chain_id
    AND c.number=snapshot.block_number AND c.block_hash=snapshot.block_hash;

CREATE VIEW published_erc4337_user_operations AS
 SELECT operation.chain_id,
    operation.configuration_digest,
    operation.block_number,
    operation.block_hash,
    operation.transaction_hash,
    operation.transaction_index,
    operation.operation_index,
    operation.event_log_index,
    operation.user_op_hash,
    operation.entry_point,
    operation.entry_point_version,
    operation.sender,
    operation.nonce,
    operation.nonce_key,
    operation.nonce_sequence,
    operation.bundler,
    operation.beneficiary,
    operation.init_kind,
    operation.factory,
    operation.paymaster,
    operation.aggregator,
    operation.success,
    operation.actual_gas_cost,
    operation.actual_gas_used,
    operation.call_gas_limit,
    operation.verification_gas_limit,
    operation.pre_verification_gas,
    operation.max_fee_per_gas,
    operation.max_priority_fee_per_gas,
    operation.paymaster_verification_gas_limit,
    operation.paymaster_post_op_gas_limit,
    operation.init_code,
    operation.factory_data,
    operation.call_data,
    operation.paymaster_and_data,
    operation.paymaster_data,
    operation.paymaster_signature,
    operation.signature,
    operation.account_gas_limits,
    operation.gas_fees,
    operation.aggregated_signature,
    operation.created_at,
    block."timestamp" AS block_timestamp,
    finality.safe_number,
    finality.finalized_number,
    covered.durable_job_id,
    covered.job_generation
   FROM (((((erc4337_user_operations operation
     JOIN canonical_blocks canonical ON (((canonical.chain_id = operation.chain_id) AND (canonical.number = operation.block_number) AND (canonical.block_hash = operation.block_hash))))
     JOIN blocks block ON (((block.chain_id = operation.chain_id) AND (block.number = operation.block_number) AND (block.hash = operation.block_hash))))
     JOIN erc4337_covered_blocks covered ON (((covered.chain_id = operation.chain_id) AND (covered.configuration_digest = operation.configuration_digest) AND (covered.block_number = operation.block_number) AND (covered.block_hash = operation.block_hash))))
     JOIN published_block_stage_results published ON (((published.chain_id = covered.chain_id) AND (published.block_number = covered.block_number) AND (published.block_hash = covered.block_hash) AND (published.stage = 'userop'::text) AND (published.stage_version = 1) AND (published.state = 'complete'::text) AND (published.durable_job_id = covered.durable_job_id) AND (published.job_generation = covered.job_generation) AND ((published.details ->> 'configuration_digest'::text) = encode(covered.configuration_digest, 'hex'::text)))))
     LEFT JOIN chain_finality finality ON ((finality.chain_id = operation.chain_id)));

CREATE VIEW watch_activity_sources AS
 SELECT inclusion.chain_id,
    inclusion.block_number,
    inclusion.block_hash,
    block."timestamp" AS block_timestamp,
    inclusion.tx_index,
    ('tx:'::text || inclusion.tx_index::text) AS source_key,
    'transaction'::text AS source_kind,
    (0)::bigint AS source_generation,
    lower((inclusion.raw ->> 'from'::text)) AS from_address,
    lower(COALESCE((inclusion.raw ->> 'to'::text), (receipt.raw ->> 'contractAddress'::text))) AS to_address,
    jsonb_build_object('block_number', (inclusion.block_number)::text, 'block_hash', ('0x'::text || encode(inclusion.block_hash, 'hex'::text)), 'timestamp', (block."timestamp")::text, 'transaction_hash', ('0x'::text || encode(inclusion.tx_hash, 'hex'::text)), 'transaction_index', (inclusion.tx_index)::text, 'kind', 'transaction', 'from', lower((inclusion.raw ->> 'from'::text)), 'to', lower(COALESCE((inclusion.raw ->> 'to'::text), (receipt.raw ->> 'contractAddress'::text))), 'value', (inclusion.raw ->> 'value'::text), 'status', (receipt.raw ->> 'status'::text)) AS activity
   FROM (((transaction_inclusions inclusion
     JOIN blocks block ON (((block.chain_id = inclusion.chain_id) AND (block.number = inclusion.block_number) AND (block.hash = inclusion.block_hash))))
     JOIN canonical_blocks canonical ON (((canonical.chain_id = inclusion.chain_id) AND (canonical.number = inclusion.block_number) AND (canonical.block_hash = inclusion.block_hash))))
     JOIN receipts receipt ON (((receipt.chain_id = inclusion.chain_id) AND (receipt.block_number = inclusion.block_number) AND (receipt.block_hash = inclusion.block_hash) AND (receipt.tx_index = inclusion.tx_index))))
UNION ALL
 SELECT event.chain_id,
    event.block_number,
    event.block_hash,
    block."timestamp" AS block_timestamp,
    inclusion.tx_index,
    ((('log:'::text || (event.log_index)::text) || ':'::text) || (event.sub_index)::text) AS source_key,
    event.standard AS source_kind,
    publication.job_generation AS source_generation,
    ('0x'::text || encode(event.from_address, 'hex'::text)) AS from_address,
    ('0x'::text || encode(event.to_address, 'hex'::text)) AS to_address,
    jsonb_build_object('block_number', (event.block_number)::text, 'block_hash', ('0x'::text || encode(event.block_hash, 'hex'::text)), 'timestamp', (block."timestamp")::text, 'transaction_hash', ('0x'::text || encode(event.transaction_hash, 'hex'::text)), 'transaction_index', (inclusion.tx_index)::text, 'kind', event.standard, 'from', ('0x'::text || encode(event.from_address, 'hex'::text)), 'to', ('0x'::text || encode(event.to_address, 'hex'::text)), 'token_address', ('0x'::text || encode(event.token_address, 'hex'::text)), 'event_kind', event.event_kind, 'log_index', (event.log_index)::text, 'sub_index', (event.sub_index)::text, 'token_id', (event.token_id)::text, 'amount', (event.amount)::text, 'decimals', (metadata.decimals)::text) AS activity
   FROM (((((token_events event
     JOIN canonical_blocks canonical ON (((canonical.chain_id = event.chain_id) AND (canonical.number = event.block_number) AND (canonical.block_hash = event.block_hash))))
     JOIN blocks block ON (((block.chain_id = event.chain_id) AND (block.number = event.block_number) AND (block.hash = event.block_hash))))
     JOIN transaction_inclusions inclusion ON (((inclusion.chain_id = event.chain_id) AND (inclusion.block_number = event.block_number) AND (inclusion.block_hash = event.block_hash) AND (inclusion.tx_hash = event.transaction_hash))))
     JOIN published_block_stage_results publication ON (((publication.chain_id = event.chain_id) AND (publication.block_hash = event.block_hash) AND (publication.stage = 'token'::text) AND (publication.stage_version = 2) AND (publication.state = 'complete'::text))))
     LEFT JOIN LATERAL ( SELECT contract.decimals
           FROM token_contracts contract
          WHERE ((contract.chain_id = event.chain_id) AND (contract.address = event.token_address) AND (contract.observed_block_number = event.block_number) AND (contract.observed_block_hash = event.block_hash) AND (contract.standard = 'erc20'::text) AND (contract.metadata_state = 'complete'::text))
          ORDER BY contract.code_hash
         LIMIT 1) metadata ON ((event.standard = 'erc20'::text)))
  WHERE ((event.event_kind = ANY (ARRAY['transfer'::text, 'mint'::text, 'burn'::text])));


-- Function schema bindings

-- Bind to the actual migration schema, including isolated test schemas.
DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION %I.enforce_enrichment_terminal_publication() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.enforce_erc4337_canonical_user_op_hash() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.enforce_proxy_artifact_resolution() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.enforce_proxy_detection_generation() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.enforce_proxy_observation_generation() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.enforce_unbound_verification_job_insert() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.enforce_uups_implementation_observation() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.enforce_uups_implementation_observation_mutation() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.enforce_uups_implementation_observation_witness() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.enforce_verified_contract_proxy_artifact() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.enforce_verified_proxy_binding() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.enforce_verifier_v2_publication() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.enqueue_derived_forward_event_after_stage_publication() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.erc4337_add_covered_block(target_chain_id numeric, target_configuration_digest bytea, target_block_number numeric, target_block_hash bytea, target_durable_job_id bigint, target_job_generation bigint) SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.erc4337_remove_block_coverage(target_chain_id numeric, target_block_number numeric, target_block_hash bytea) SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.erc4337_remove_covered_block(target_chain_id numeric, target_configuration_digest bytea, target_block_number numeric) SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.erc4337_remove_detached_coverage() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.etherview_guard_erc20_balance_reconciliation() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.etherview_guard_nft_metadata_update_observation() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.proxy_interaction_coverage_contains(target_chain_id numeric, target_start_block numeric, target_start_hash bytea, target_end_block numeric, target_end_hash bytea) SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.ens_sync_publication_current(bigint) SET search_path = %I, pg_catalog', current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.ens_effective_publication_current(bigint) SET search_path = %I, pg_catalog', current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.notify_ens_source_change() SET search_path = %I, pg_catalog', current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.prune_ens_event_window() SET search_path = %I, pg_catalog', current_schema(), current_schema());

    EXECUTE format('ALTER FUNCTION %I.refresh_proxy_interaction_coverage_block(target_chain_id numeric, target_block_number numeric) SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.refresh_proxy_interaction_coverage_from_canonical() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.refresh_proxy_interaction_coverage_from_journal() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.refresh_proxy_interaction_coverage_from_outbox() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.refresh_proxy_interaction_coverage_from_stage_result() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.reject_durable_stage_publication_mutation() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.reject_proxy_evidence_mutation() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.reject_verified_proxy_binding_mutation() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.reject_verifier_v2_result_mutation() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
    EXECUTE format('ALTER FUNCTION %I.require_enrichment_publication_protocol() SET search_path = %I, pg_catalog',
        current_schema(), current_schema());
END;
$$;
