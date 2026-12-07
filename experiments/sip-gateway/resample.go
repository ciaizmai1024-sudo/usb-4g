package main

import "math"

// Low-pass FIR resampler for exact 20 ms telephony frames. A 31-tap windowed
// sinc with 1.7 kHz cutoff reduces aliasing before 8->4 kHz and 16->8 kHz.
// State is retained across frames; do not share an instance across streams.
type decimator struct {
	factor  int
	coeff   []float64
	history []float64
	phase   int
}

func newDecimator(rate, factor int) *decimator {
	const taps = 63
	const cutoff = 1700.0
	c := make([]float64, taps)
	sum := 0.0
	for i := range c {
		x := float64(i - (taps-1)/2)
		v := 2 * cutoff / float64(rate)
		if x != 0 {
			v = math.Sin(2*math.Pi*cutoff*x/float64(rate)) / (math.Pi * x)
		}
		w := 0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/float64(taps-1))
		c[i] = v * w
		sum += c[i]
	}
	for i := range c {
		c[i] /= sum
	}
	return &decimator{factor: factor, coeff: c, history: make([]float64, taps)}
}
func (d *decimator) process(in []int16) []int16 {
	out := make([]int16, 0, (len(in)+d.factor-1)/d.factor)
	for _, v := range in {
		copy(d.history[1:], d.history[:len(d.history)-1])
		d.history[0] = float64(v)
		d.phase++
		if d.phase < d.factor {
			continue
		}
		d.phase = 0
		y := 0.0
		for i, c := range d.coeff {
			y += c * d.history[i]
		}
		if y > 32767 {
			y = 32767
		}
		if y < -32768 {
			y = -32768
		}
		out = append(out, int16(math.Round(y)))
	}
	return out
}
