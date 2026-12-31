-- The app no longer asks for or keeps whether an attendee agreed to be recorded.
ALTER TABLE trainees DROP COLUMN IF EXISTS consent_at;
