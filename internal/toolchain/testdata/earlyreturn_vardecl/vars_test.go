package fixture

import "os"

// A package-level variable set from the environment is read in every test of
// the package, in whichever file it is declared.
var sharedMode = os.Getenv("NEEDS_THIS")

var constantMode = "fixed"
