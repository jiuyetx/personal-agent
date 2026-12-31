DO $$
BEGIN
 IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$' OR to_regnamespace('agent') IS NOT NULL
    OR current_user='pa_webchat' OR pg_has_role('pa_webchat',current_user,'MEMBER') THEN
  RAISE EXCEPTION 'expected isolated webchat database and separate owner';
 END IF;
END $$;
-- Separate leases keep a slow interest model or link check from blocking Gmail.
CREATE OR REPLACE FUNCTION webchat.claim_scheduled(p_limit integer)
RETURNS TABLE(owner_id bigint,id text)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog,pg_temp AS $$
BEGIN
 IF p_limit < 1 OR p_limit > 16 THEN RAISE EXCEPTION 'invalid claim limit'; END IF;
 RETURN QUERY UPDATE webchat.scheduled s SET claimed_until=statement_timestamp()+interval '10 minutes'
 FROM (SELECT d.owner_id,d.id FROM webchat.scheduled d WHERE d.status='active' AND d.kind<>'interest_brief'
 AND d.next_run_at<=statement_timestamp() AND (d.claimed_until IS NULL OR d.claimed_until<=statement_timestamp())
 ORDER BY d.next_run_at LIMIT p_limit FOR UPDATE SKIP LOCKED) due
 WHERE s.owner_id=due.owner_id AND s.id=due.id RETURNING s.owner_id,s.id;
END $$;
CREATE OR REPLACE FUNCTION webchat.claim_interest_scheduled(p_limit integer)
RETURNS TABLE(owner_id bigint,id text)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog,pg_temp AS $$
BEGIN
 IF p_limit < 1 OR p_limit > 16 THEN RAISE EXCEPTION 'invalid claim limit'; END IF;
 RETURN QUERY UPDATE webchat.scheduled s SET claimed_until=statement_timestamp()+interval '10 minutes'
 FROM (SELECT d.owner_id,d.id FROM webchat.scheduled d WHERE d.status='active' AND d.kind='interest_brief'
 AND d.next_run_at<=statement_timestamp() AND (d.claimed_until IS NULL OR d.claimed_until<=statement_timestamp())
 ORDER BY d.next_run_at LIMIT p_limit FOR UPDATE SKIP LOCKED) due
 WHERE s.owner_id=due.owner_id AND s.id=due.id RETURNING s.owner_id,s.id;
END $$;
REVOKE ALL ON FUNCTION webchat.claim_scheduled(integer),webchat.claim_interest_scheduled(integer) FROM PUBLIC,pa_webchat;
GRANT EXECUTE ON FUNCTION webchat.claim_scheduled(integer),webchat.claim_interest_scheduled(integer) TO pa_webchat;
