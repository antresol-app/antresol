-- The optimizer's quality rule changed: a probe window's SSIM and p5, and
-- the mean SSIM, are held to the tier's floor or the window's own best (at
-- the best quality end) less the tier's SSIMDelta, whichever is lower, but
-- never under the floor less twice SSIMDelta (optimize.Floor.relaxed). Film
-- grain had kept grainy remuxes under the absolute floors at any value. The
-- skips decided by the old rule go, as in 0135, so those files are looked at
-- again.
DELETE FROM optimize_skip WHERE reason IN ('quality_unreachable', 'quality', 'not_worth_probed', 'scene_over_source');
UPDATE optimize_jobs SET quality_json = '' WHERE state = 'queued' AND quality_json <> '';
DELETE FROM settings WHERE key = 'optimize_library_check';
