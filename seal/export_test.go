package seal

// SignForTest is the signing itself, without a route, so its allocations can be counted alone.
var SignForTest = (*Signer).sign
