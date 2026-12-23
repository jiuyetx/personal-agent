BEGIN;
CREATE EXTENSION IF NOT EXISTS vector;
CREATE TABLE IF NOT EXISTS agent.embeddings (
 digest text PRIMARY KEY,
 memory_id bigint REFERENCES agent.memories(id) ON DELETE CASCADE,
 embedding vector(1024) NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS embedding_memory_id ON agent.embeddings(memory_id);
GRANT SELECT, INSERT, DELETE ON agent.embeddings TO personal_agent;
CREATE OR REPLACE FUNCTION agent.clear_old_embedding() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 DELETE FROM agent.embeddings WHERE memory_id=NEW.id;
 RETURN NEW;
END
$$;
DROP TRIGGER IF EXISTS invalidate_embedding ON agent.memories;
CREATE TRIGGER invalidate_embedding AFTER UPDATE OF status,topic,content ON agent.memories
 FOR EACH ROW EXECUTE FUNCTION agent.clear_old_embedding();
COMMIT;
