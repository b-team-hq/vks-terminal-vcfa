// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// choices is what the user chooses in a kubeconfig.
type choices struct {
	Current  string `json:"current-context"`
	Contexts []struct {
		Name    string `json:"name"`
		Context struct {
			Namespace string `json:"namespace"`
		} `json:"context"`
	} `json:"contexts"`
}

// apply returns the kubeconfig (JSON) with the choices made in old, and everything else as it was.
func apply(old choices, kubeconfig []byte) ([]byte, error) {
	var config map[string]any
	if err := json.Unmarshal(kubeconfig, &config); err != nil {
		return nil, err
	}
	if config == nil {
		return nil, errors.New("not a kubeconfig")
	}
	config["current-context"] = old.Current
	namespaces := map[string]string{}
	for _, c := range old.Contexts {
		namespaces[c.Name] = c.Context.Namespace
	}
	contexts, _ := config["contexts"].([]any)
	for _, c := range contexts {
		entry, _ := c.(map[string]any)
		name, _ := entry["name"].(string)
		context, _ := entry["context"].(map[string]any)
		if context == nil {
			return nil, fmt.Errorf("context %q is not one", name)
		}
		// A context without a namespace in old keeps the new one's.
		if ns := namespaces[name]; ns != "" {
			context["namespace"] = ns
		}
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(config)
	return b.Bytes(), err
}
