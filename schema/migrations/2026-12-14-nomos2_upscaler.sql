-- Nomos2 (4xNomos2_realplksr_dysample) upscaler, served by sc-worker.
INSERT INTO public.upscale_models (id, name_in_worker, is_active, is_default, is_hidden)
VALUES ('7104d15f-20d7-4ec3-a0f2-ae1d46c51f2e', 'Nomos2', true, false, true);

-- Once the worker serves Nomos2: make it the default and retire AuraSR.
-- Requests that still name AuraSR run on the default (see CreateUpscaleRequest.Validate).
UPDATE public.upscale_models SET is_default = true, is_hidden = false
WHERE id = '7104d15f-20d7-4ec3-a0f2-ae1d46c51f2e';
UPDATE public.upscale_models SET is_default = false, is_active = false, is_hidden = true
WHERE id = 'e94a23f3-d9a4-45e9-bb08-9c7e6bce7b72';
