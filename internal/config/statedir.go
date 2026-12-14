package config

// StateDir is where a node keeps what must outlast a restart (the configuration from the
// overview, the measured speed) and, on Windows, the runners of process classes: /var/lib/arsch,
// on Windows \arsch on the system drive, a short path for the deep trees of a job's checkout.
var StateDir = "/var/lib/arsch"
