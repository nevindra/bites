package seal

// SignForTest is the signing itself, without a route, so its allocations can be counted alone.
var SignForTest = (*Signer).sign

// CollideKeyIDs gives every key of s the key id of its last one, the 32-bit collision two real
// keys could have.
func CollideKeyIDs[T any](s *Sealer[T]) {
	for i := range s.keys {
		s.keys[i].id = s.keys[len(s.keys)-1].id
	}
}
