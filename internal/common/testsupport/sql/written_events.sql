-- Outbox observer: a throwaway trigger that records which events a test actually wrote.
-- Created by the schema owner inside the test database only; never part of the migrations.

-- name: CreateWrittenEventsTable :exec
CREATE TABLE public.zz_written_events (event_type text);

-- name: CreateWrittenEventsFunction :exec
CREATE FUNCTION public.zz_note_written_event() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $f$
BEGIN INSERT INTO public.zz_written_events VALUES (NEW.payload->'metadata'->>'event_type'); RETURN NULL; END $f$;

-- name: CreateWrittenEventsTrigger :exec
CREATE TRIGGER zz_note_written_event AFTER INSERT ON common.outbox FOR EACH ROW EXECUTE FUNCTION public.zz_note_written_event();

-- name: CountWrittenEvents :one
SELECT count(*) FROM public.zz_written_events WHERE event_type = @event_type;
