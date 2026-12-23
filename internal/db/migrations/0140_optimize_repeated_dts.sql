-- The optimizer's decode check failed sound results on ffmpeg's "Last message
-- repeated N times" alone: the line it counts, a harmless one of the null
-- muxer, had been left out already. The check now has ffmpeg repeat the line
-- instead. The files that failed on nothing else are taken again. Their jobs
-- count as skipped, not failed: a file with a failed job is left to a person
-- (optimize.Store.UndoneFiles). An error that says anything beside the counts
-- was a real one and stays.
UPDATE optimize_jobs SET state = 'skipped'
WHERE state = 'failed' AND reason = 'verify' AND error LIKE 'decode at %: Last message repeated %'
  AND trim(replace(replace(substr(error, instr(error, '%: ') + 3), 'Last message repeated ', ''), ' times', ''),
    '0123456789 ' || char(10)) = '';
-- And the skip rows of those files go, where such a job wrote them: a row is
-- of the file's latest judgement. (Only the update above leaves a job skipped
-- for "verify".)
DELETE FROM optimize_skip WHERE reason = 'verify' AND 'skipped' = (
  SELECT j.state FROM optimize_jobs j WHERE j.file_id = optimize_skip.file_id AND j.reason = 'verify' ORDER BY j.id DESC LIMIT 1);
-- The daily library pass (optimize.AutoLibraryEnqueue) looks again in the next
-- open window instead of a day later.
DELETE FROM settings WHERE key = 'optimize_library_check';
