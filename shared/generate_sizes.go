package shared

import "math"

// GenerateSize is one image size the generation models serve.
type GenerateSize struct {
	Width  int32
	Height int32
}

// GENERATE_SIZES are the only sizes generations run at: about a megapixel at the common
// aspect ratios (the website's sizes plus the flipped 4:5 and 2.4:1). The worker compiles
// its models for a fixed set of shapes ahead of time, and a size outside that set makes the
// first job at it wait for a recompile, so any other request is snapped to one of these.
var GENERATE_SIZES = []GenerateSize{
	{1024, 1024}, // 1:1
	{896, 1120},  // 4:5
	{1120, 896},  // 5:4
	{832, 1248},  // 2:3
	{1248, 832},  // 3:2
	{720, 1280},  // 9:16
	{1280, 720},  // 16:9
	{640, 1536},  // 1:2.4
	{1536, 640},  // 2.4:1
}

// SnapGenerateSize returns the size in GENERATE_SIZES whose aspect ratio is closest to
// width:height (compared on a log scale, so 1:2 and 2:1 are equally far from 1:1).
func SnapGenerateSize(width, height int32) (int32, int32) {
	if width <= 0 || height <= 0 {
		return GENERATE_SIZES[0].Width, GENERATE_SIZES[0].Height
	}
	want := math.Log(float64(width) / float64(height))
	best := GENERATE_SIZES[0]
	bestDist := math.Inf(1)
	for _, s := range GENERATE_SIZES {
		d := math.Abs(math.Log(float64(s.Width)/float64(s.Height)) - want)
		if d < bestDist {
			best, bestDist = s, d
		}
	}
	return best.Width, best.Height
}
