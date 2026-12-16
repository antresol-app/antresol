-- optimize_jobs.quality_json: what the picture of a job was measured at
-- (optimize.QualityReport as JSON: the tier, the rate control and its
-- parameter, the SSIM figures of the probe windows); '' when it was not
-- measured (music, an audio-only job, a job from before the probes).
ALTER TABLE optimize_jobs ADD COLUMN quality_json TEXT NOT NULL DEFAULT '';
