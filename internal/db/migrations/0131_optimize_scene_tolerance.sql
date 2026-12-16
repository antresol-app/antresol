-- The optimizer now lets a 30 s stretch of a result be up to 15 % bigger
-- than the source's (optimize.sceneTolerancePct); it refused any growth
-- before. The files it skipped as scene_over_source were judged by the strict
-- rule: their skip rows go, so they are looked at again. The stamp holds the
-- file and its parameters only, no version of the rules, so a changed rule
-- reopens its skips here.
DELETE FROM optimize_skip WHERE reason = 'scene_over_source';
