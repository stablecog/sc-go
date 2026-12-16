package shared

import "testing"

func TestSnapGenerateSize(t *testing.T) {
	cases := []struct{ w, h, ew, eh int32 }{
		{1024, 1024, 1024, 1024},
		{256, 256, 1024, 1024},
		{512, 768, 832, 1248},
		{832, 1248, 832, 1248},
		{1248, 832, 1248, 832},
		{896, 1120, 896, 1120},
		{1000, 800, 1120, 896},
		{576, 1024, 720, 1280},
		{1920, 1080, 1280, 720},
		{1536, 640, 1536, 640},
		{256, 1536, 640, 1536},
		{1536, 256, 1536, 640},
		{0, 0, 1024, 1024},
	}
	for _, c := range cases {
		w, h := SnapGenerateSize(c.w, c.h)
		if w != c.ew || h != c.eh {
			t.Errorf("SnapGenerateSize(%d, %d) = %dx%d, want %dx%d", c.w, c.h, w, h, c.ew, c.eh)
		}
	}
	for _, s := range GENERATE_SIZES {
		if w, h := SnapGenerateSize(s.Width, s.Height); w != s.Width || h != s.Height {
			t.Errorf("%dx%d snapped to %dx%d", s.Width, s.Height, w, h)
		}
	}
}
