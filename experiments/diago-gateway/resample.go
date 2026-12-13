package gateway

import "math"

// Stateful bounded FIR decimator adapted from the existing sipgo experiment.
// Separate instances per direction; never use concurrently.
type decimator struct {
	coeff   [63]float64
	history [63]float64
	phase   int
}

func newDecimator(rate int) *decimator {
	// Each direction has a different output rate. A 1.7kHz cutoff is
	// appropriate for 4kHz modem injection, not 8kHz SIP playback.
	cutoff := float64(rate) * (0.425 / 2)
	d := &decimator{}
	sum := 0.0
	for i := range d.coeff {
		x := float64(i - 31)
		v := 2 * cutoff / float64(rate)
		if x != 0 {
			v = math.Sin(2*math.Pi*cutoff*x/float64(rate)) / (math.Pi * x)
		}
		w := 0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/62)
		d.coeff[i] = v * w
		sum += d.coeff[i]
	}
	for i := range d.coeff {
		d.coeff[i] /= sum
	}
	return d
}
func (d *decimator) process(dst, src []int16) bool {
	if len(src) != 2*len(dst) {
		return false
	}
	j := 0
	for _, v := range src {
		copy(d.history[1:], d.history[:len(d.history)-1])
		d.history[0] = float64(v)
		d.phase++
		if d.phase < 2 {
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
		dst[j] = int16(math.Round(y))
		j++
	}
	return j == len(dst)
}
