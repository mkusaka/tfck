package main

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
)

func readWaivers(file string) (map[string]string, error) {
	if file == "" {
		return nil, nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var reasons map[string]string
	if err = json.Unmarshal(b, &reasons); err != nil {
		return nil, err
	}
	for id, reason := range reasons {
		if len(id) != 24 || strings.TrimSpace(reason) == "" {
			return nil, errors.New("expected diagnostic ID and a reason")
		}
	}
	return reasons, nil
}
