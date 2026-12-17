//go:build runtimee2e || previewmetadatae2e

package balanceoracle

import "fmt"

const monitoredTables = "native_balance_observations,native_balance_publications,native_balance_conflicts,native_balance_retirements," +
	"balance_acquisitions,bal_acquisitions,account_inputs,block_inputs,state_input_groups,stage_state_inputs," +
	"genesis_account_observations,genesis_state_imports,block_stage_results,durable_stage_publications"

// InstallWriteMonitor instruments only the disposable fixture database. Events
// commit with the writer, exposing updates and insert/delete pairs even when
// before/after counts agree. Keep group IDs across a joint input/group delete.
func InstallWriteMonitor(chain, first, last uint64) string {
	return fmt.Sprintf(`DO $install$
DECLARE relation text;
BEGIN
	CREATE SCHEMA balance_monitor;
	-- Installing and disabling triggers require SHARE ROW EXCLUSIVE. This
	-- drains writers while allowing ongoing reads. Acquire the entire set
	-- without waiting so workers can lock the tables in a different order.
	-- No DDL locks are held during the HTTP queries.
	CREATE FUNCTION balance_monitor.lock_tables() RETURNS void LANGUAGE plpgsql AS $lock$
	BEGIN
		FOR attempt IN 1..500 LOOP
			BEGIN
				LOCK TABLE %[4]s IN SHARE ROW EXCLUSIVE MODE NOWAIT;
				RETURN;
			EXCEPTION WHEN lock_not_available THEN
				IF attempt=500 THEN RAISE; END IF;
			END;
			PERFORM pg_sleep(0.02);
		END LOOP;
	END $lock$;
	PERFORM balance_monitor.lock_tables();
	CREATE TABLE balance_monitor.events (operation text);
	CREATE TABLE balance_monitor.groups (id bigint PRIMARY KEY);
	CREATE FUNCTION balance_monitor.capture() RETURNS trigger LANGUAGE plpgsql AS $capture$
	DECLARE r record;
	BEGIN
		FOR r IN SELECT OLD.* WHERE TG_OP <> 'INSERT' UNION ALL SELECT NEW.* WHERE TG_OP <> 'DELETE' LOOP
			IF TG_ARGV[0]='stage_state_inputs' THEN
				CONTINUE WHEN NOT EXISTS (SELECT FROM balance_monitor.groups WHERE id=r.group_id);
			ELSIF TG_ARGV[0] IN ('genesis_account_observations','genesis_state_imports') THEN
				CONTINUE WHEN r.chain_id<>%[1]d OR %[2]d<>0;
			-- Retirements carry job identity instead of block coordinates. No
			-- repair may run anywhere in this disposable database during reads.
			ELSIF TG_ARGV[0]<>'native_balance_retirements' THEN
				CONTINUE WHEN r.chain_id<>%[1]d OR r.block_number NOT BETWEEN %[2]d AND %[3]d;
				CASE TG_ARGV[0]
				WHEN 'state_input_groups' THEN
					CONTINUE WHEN NOT starts_with(r.consumer,'native_balance@2/');
					INSERT INTO balance_monitor.groups VALUES (r.id) ON CONFLICT DO NOTHING;
				WHEN 'account_inputs' THEN
					CONTINUE WHEN r.operation<>'summary@1';
				WHEN 'block_inputs' THEN
					CONTINUE WHEN r.kind NOT IN ('state_diff@3','full_prestate@1');
				WHEN 'block_stage_results','durable_stage_publications' THEN
					CONTINUE WHEN r.stage<>'native_balance' OR r.stage_version<>2;
				ELSE NULL;
				END CASE;
			END IF;
			INSERT INTO balance_monitor.events VALUES (TG_ARGV[0]||'.'||TG_OP);
			EXIT;
		END LOOP;
		RETURN NULL;
	END $capture$;
	FOREACH relation IN ARRAY string_to_array('%[4]s',',') LOOP
		EXECUTE format('CREATE TRIGGER balance_monitor AFTER INSERT OR UPDATE OR DELETE ON %%I
			FOR EACH ROW EXECUTE FUNCTION balance_monitor.capture(%%L)',relation,relation);
	END LOOP;
	INSERT INTO balance_monitor.groups SELECT id FROM state_input_groups
		WHERE chain_id=%[1]d AND block_number BETWEEN %[2]d AND %[3]d AND starts_with(consumer,'native_balance@2/');

	CREATE FUNCTION balance_monitor.stop() RETURNS jsonb LANGUAGE plpgsql AS $stop$
	DECLARE report jsonb; relation text;
	BEGIN
		PERFORM balance_monitor.lock_tables();
		SELECT coalesce(jsonb_object_agg(operation,n),'{}') INTO report
		  FROM (SELECT operation,count(*) n FROM balance_monitor.events GROUP BY operation) counts;
		-- Dropping the triggers would require exclusive access against
		-- live readers. The disposable fixture owns the disabled triggers.
		FOREACH relation IN ARRAY string_to_array('%[4]s',',') LOOP
			EXECUTE format('ALTER TABLE %%I DISABLE TRIGGER balance_monitor',relation);
		END LOOP;
		RETURN report;
	END $stop$;
END $install$`, chain, first, last, monitoredTables)
}
