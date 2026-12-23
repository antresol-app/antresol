-- A 30 s stretch of the optimizer's result that grew by less than 1 MiB is no
-- longer over the tolerance (optimize.sceneFree): end titles a few tens of KB
-- bigger refused whole films. The files skipped for such a stretch alone are
-- looked at again. The job's error names the largest growth: "... the largest
-- from 3050 s: 410476 bytes, the source's 345557 (+18.8 %); ...". It is the
-- largest by percent: a file with another stretch that grew more in bytes is
-- skipped again.
DELETE FROM optimize_skip WHERE reason = 'scene_over_source' AND file_id IN (
  SELECT j.file_id FROM optimize_jobs j
  WHERE j.reason = 'scene_over_source'
    AND j.id = (SELECT MAX(l.id) FROM optimize_jobs l WHERE l.file_id = j.file_id)
    AND instr(j.error, ' s: ') > 0 AND instr(j.error, ' bytes, the source''s ') > 0
    AND CAST(substr(j.error, instr(j.error, ' s: ') + 4) AS INTEGER)
      - CAST(substr(j.error, instr(j.error, ' bytes, the source''s ') + 21) AS INTEGER) < 1048576);
-- The daily library pass (optimize.AutoLibraryEnqueue) looks again in the next
-- open window instead of a day later.
DELETE FROM settings WHERE key = 'optimize_library_check';
