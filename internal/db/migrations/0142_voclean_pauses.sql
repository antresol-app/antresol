-- Cleaned voice-overs: the lag is now taken from the fronts alone (the
-- centres' different voices pulled it away), and an original left in the
-- voice-over with its polarity inverted is found and cleaned
-- (internal/voclean Measure.Inverted). Those refused by the checks this
-- changes are measured again.
UPDATE cleaned_audio SET state = 'queued', measure_json = '', retry_at = NULL
 WHERE state = 'not_eligible'
   AND (measure_json LIKE '%front residual%'
     OR measure_json LIKE '%a dub, not a voice-over%'
     OR measure_json LIKE '%another cut%');
