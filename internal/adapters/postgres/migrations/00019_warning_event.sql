-- +goose Up

-- The event of a job that succeeded with warnings, such as a backup that
-- could not read every file. Until now only the contacts that asked for
-- every success heard of one.
ALTER TABLE contacts DROP CONSTRAINT contacts_job_events_check;
ALTER TABLE contacts ADD CONSTRAINT contacts_job_events_check
    CHECK (job_events <@ ARRAY['succeeded', 'warning', 'failed', 'interrupted']::text[]);
ALTER TABLE schedule_contacts DROP CONSTRAINT schedule_contacts_events_check;
ALTER TABLE schedule_contacts ADD CONSTRAINT schedule_contacts_events_check
    CHECK (cardinality(events) > 0 AND events <@ ARRAY['succeeded', 'warning', 'failed', 'interrupted', 'missed']::text[]);
ALTER TABLE deliveries DROP CONSTRAINT deliveries_event_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_event_check
    CHECK (event IN ('succeeded', 'warning', 'failed', 'interrupted', 'missed'));

-- Who asked to hear of failures hears of these too: the choice did not
-- exist when they were asked, and a backup that leaves files out every
-- night is what they meant.
UPDATE schedule_contacts SET events = (
    SELECT array_agg(e ORDER BY array_position(ARRAY['succeeded', 'warning', 'failed', 'interrupted', 'missed'], e))
    FROM unnest(array_append(events, 'warning')) AS e)
WHERE 'failed' = ANY (events);
UPDATE contacts SET job_events = (
    SELECT array_agg(e ORDER BY array_position(ARRAY['succeeded', 'warning', 'failed', 'interrupted', 'missed'], e))
    FROM unnest(array_append(job_events, 'warning')) AS e)
WHERE 'failed' = ANY (job_events);

-- +goose Down
-- A link that has only this event would have none: its schedule stops
-- notifying the contact.
DELETE FROM deliveries WHERE event = 'warning';
DELETE FROM schedule_contacts WHERE events = ARRAY['warning']::text[];
UPDATE schedule_contacts SET events = array_remove(events, 'warning') WHERE 'warning' = ANY (events);
UPDATE contacts SET job_events = array_remove(job_events, 'warning') WHERE 'warning' = ANY (job_events);
ALTER TABLE deliveries DROP CONSTRAINT deliveries_event_check;
ALTER TABLE deliveries ADD CONSTRAINT deliveries_event_check
    CHECK (event IN ('succeeded', 'failed', 'interrupted', 'missed'));
ALTER TABLE schedule_contacts DROP CONSTRAINT schedule_contacts_events_check;
ALTER TABLE schedule_contacts ADD CONSTRAINT schedule_contacts_events_check
    CHECK (cardinality(events) > 0 AND events <@ ARRAY['succeeded', 'failed', 'interrupted', 'missed']::text[]);
ALTER TABLE contacts DROP CONSTRAINT contacts_job_events_check;
ALTER TABLE contacts ADD CONSTRAINT contacts_job_events_check
    CHECK (job_events <@ ARRAY['succeeded', 'failed', 'interrupted']::text[]);
