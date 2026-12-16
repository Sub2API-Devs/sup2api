-- modelcheck 0002: the insufficient state (0.2.1).
-- A verification none of whose rounds had three valid answers has no
-- calibrated probability: it is stored as insufficient, never as a
-- mismatch. valid_samples is the most valid answers of one round (of 3).

ALTER TABLE plg_modelcheck__results
    ADD COLUMN IF NOT EXISTS valid_samples integer NOT NULL DEFAULT 0;

-- Up to 0.2.0 such a verification was stored as mismatched, with the top
-- candidate's vote share as its probability: it judged nothing.
UPDATE plg_modelcheck__results
   SET state = 'insufficient', top_probability = 0, top_candidates = '[]'::jsonb
 WHERE state = 'mismatched' AND probability_status = 'uncalibrated';
