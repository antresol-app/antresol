-- The optimizer's probes on Intel QSV measured windows shifted by five
-- frames (the QSV decoder misplaces the frames after a seek), so a file
-- could be judged quality_unreachable at QP16 on SSIM .72 (2026-12-16). The
-- probes now decode their windows on the CPU and refuse a misaligned
-- measurement. The skip rows carry no time to tell the suspect verdicts
-- (v0.8.61 on) from older ones, so every quality_unreachable skip goes and
-- those files are probed again.
DELETE FROM optimize_skip WHERE reason = 'quality_unreachable';
