// Package buildcode names the code this binary was built from, for caches whose
// entries only the code that wrote them may read.
package buildcode

// Wait and Reply are hashes of the sources behind the tl --wait cache and the
// replies cache; internal/gobuild computes them and sets them with -X. A binary
// built otherwise has them empty and uses no cache.
var Wait, Reply string
