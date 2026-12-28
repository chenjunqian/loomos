package agentrt

import "os"

func osGetwd() (string, error) { return os.Getwd() }
