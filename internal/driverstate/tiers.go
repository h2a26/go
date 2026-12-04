package driverstate

// Tiers in bit order: tier_mask bit i is Tiers[i]. Append only; a bit never changes
// meaning, because dispatch and location read masks written by older versions.
var Tiers = []string{"car", "car_plus", "car_xl"}

// TierMask encodes tier names; unknown names are ignored.
func TierMask(names ...string) uint32 {
	var m uint32
	for _, n := range names {
		for i, t := range Tiers {
			if t == n {
				m |= 1 << i
			}
		}
	}
	return m
}

// TierNames decodes a mask.
func TierNames(mask uint32) []string {
	var out []string
	for i, t := range Tiers {
		if mask&(1<<i) != 0 {
			out = append(out, t)
		}
	}
	return out
}

// HasTier reports whether mask includes tier.
func HasTier(mask uint32, tier string) bool { m := TierMask(tier); return m != 0 && mask&m == m }
