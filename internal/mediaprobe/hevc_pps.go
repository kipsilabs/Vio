package mediaprobe

// HEVCMayUseTiles reports whether a picture parameter set, given as its NAL
// unit without the two-byte header, enables tiles (H.265 7.3.2.3). One that
// ends before the flag reports true, since tiles can't be ruled out. Level 6
// allows more tiles per picture than level 5, so playback can't let a tiled
// stream tagged level 6 onto a lower-level decoder by its picture buffer.
func HEVCMayUseTiles(pps []byte) bool {
	b := rbsp(pps)
	b.ue()    // pps_pic_parameter_set_id
	b.ue()    // pps_seq_parameter_set_id
	b.bits(7) // dependent slices, output flag, extra slice header bits, sign hiding, CABAC init
	b.ue()    // num_ref_idx_l0_default_active_minus1
	b.ue()    // num_ref_idx_l1_default_active_minus1
	b.ue()    // init_qp_minus26; signed codes have the same length
	b.bits(2) // constrained intra prediction and transform skip
	if b.bits(1) == 1 {
		b.ue() // diff_cu_qp_delta_depth
	}
	b.ue()    // pps_cb_qp_offset
	b.ue()    // pps_cr_qp_offset
	b.bits(4) // slice chroma offsets, weighted prediction (P, B), transform bypass
	return b.bits(1) == 1 || b.bad
}

// codecBits reads Exp-Golomb and fixed-width fields from an RBSP.
type codecBits struct {
	data []byte
	pos  int
	bad  bool
}

func (b *codecBits) bits(n int) uint64 {
	if b.bad || n < 0 || n > 64 || n > len(b.data)*8-b.pos {
		b.bad = true
		return 0
	}
	var value uint64
	for range n {
		value = value<<1 | uint64(b.data[b.pos/8]>>(7-b.pos%8)&1)
		b.pos++
	}
	return value
}

func (b *codecBits) ue() uint64 {
	zeros := 0
	for !b.bad && b.bits(1) == 0 {
		zeros++
		if zeros > 31 {
			b.bad = true
			return 0
		}
	}
	return (uint64(1)<<zeros - 1) + b.bits(zeros)
}

// rbsp removes the emulation prevention bytes from a bounded parameter set.
func rbsp(nal []byte) codecBits {
	data := make([]byte, 0, len(nal))
	for i := 0; i < len(nal); i++ {
		if i+2 < len(nal) && nal[i] == 0 && nal[i+1] == 0 && nal[i+2] == 3 {
			data = append(data, 0, 0)
			i += 2
			continue
		}
		data = append(data, nal[i])
	}
	return codecBits{data: data}
}
