-- Fault injection for the wired http tests: throwaway triggers installed by the schema owner inside one test database,
-- never part of the migrations. Test support only.

-- name: CreateFailTargetsTable :exec
CREATE TABLE public.zz_fail_targets (target_id text);

-- name: CreateFailOnTargetFunction :exec
CREATE OR REPLACE FUNCTION public.zz_fail_on_target() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $f$
BEGIN
    IF EXISTS (SELECT 1 FROM public.zz_fail_targets WHERE target_id = NEW.target_id::text) THEN RAISE EXCEPTION 'test: the second batch fails'; END IF;
    RETURN NEW;
END $f$;

-- name: CreateFailOnTargetTriggerOrders :exec
CREATE TRIGGER zz_fail_on_target BEFORE INSERT ON orders.credit_applications FOR EACH ROW EXECUTE FUNCTION public.zz_fail_on_target();

-- name: CreateFailOnTargetTriggerPurchase :exec
CREATE TRIGGER zz_fail_on_target BEFORE INSERT ON purchase.credit_applications FOR EACH ROW EXECUTE FUNCTION public.zz_fail_on_target();

-- name: InsertFailTarget :exec
INSERT INTO public.zz_fail_targets (target_id) VALUES (@target_id);

-- name: ClearFailTargets :exec
DELETE FROM public.zz_fail_targets;

-- name: CreateSkipBatchUpdateFunction :exec
CREATE OR REPLACE FUNCTION inventory.lk_skip_batch_update() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;

-- name: CreateSkipBatchUpdateTrigger :exec
CREATE TRIGGER lk_skip_batch_update BEFORE UPDATE ON inventory.batches FOR EACH ROW EXECUTE FUNCTION inventory.lk_skip_batch_update();

-- name: DropSkipBatchUpdateFunction :exec
-- CASCADE takes the trigger on it along.
DROP FUNCTION inventory.lk_skip_batch_update() CASCADE;

-- name: CreateFailOutboxFunction :exec
CREATE OR REPLACE FUNCTION common.lk_fail_outbox() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected outbox failure'; END $$;

-- name: CreateFailOutboxTrigger :exec
CREATE TRIGGER lk_fail_outbox BEFORE INSERT ON common.outbox FOR EACH ROW EXECUTE FUNCTION common.lk_fail_outbox();

-- name: DropFailOutboxFunction :exec
-- CASCADE takes the trigger on it along.
DROP FUNCTION IF EXISTS common.lk_fail_outbox() CASCADE;
