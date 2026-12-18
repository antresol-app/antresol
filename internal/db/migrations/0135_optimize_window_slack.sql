-- The optimizer's quality rule changed: a probe window may miss the tier's
-- SSIM, p5 and lift floors by .005 when the mean SSIM over the windows
-- reaches the floor (optimize.windowSlack). The skips decided by the old
-- rule go, on every server, so those files are looked at again: the probes
-- found no value that passed (quality_unreachable) or none small enough
-- (not_worth_probed, the line between the two moved with the rule), the
-- result's re-measure missed the floor (quality), and scene_over_source,
-- reached only after the old rule passed a value that the new one may beat.
-- The stamp holds the file and its parameters only, no version of the rules,
-- so a changed rule reopens its skips here.
DELETE FROM optimize_skip WHERE reason IN ('quality_unreachable', 'quality', 'not_worth_probed', 'scene_over_source');
-- A queued job that keeps the choice of its probes (queued again after them)
-- would encode at it without probing: the choice was made by the old rule.
UPDATE optimize_jobs SET quality_json = '' WHERE state = 'queued' AND quality_json <> '';
-- The daily library pass (optimize.AutoLibraryEnqueue) queues the freed
-- files; forgetting when it last ran lets it do so in the next open window
-- instead of a day later.
DELETE FROM settings WHERE key = 'optimize_library_check';
