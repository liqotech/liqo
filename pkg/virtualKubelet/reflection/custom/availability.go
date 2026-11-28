// Copyright 2019-2026 The Liqo Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package custom

import (
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
)

// terminalReflectionError reports whether listing this resource can never succeed
// for the current identity. A missing namespace is not terminal: the namespace
// may be created after reflection starts.
func terminalReflectionError(err error) bool {
	if err == nil {
		return false
	}
	if kerrors.IsForbidden(err) || meta.IsNoMatchError(err) {
		return true
	}
	if !kerrors.IsNotFound(err) {
		return false
	}
	status, ok := err.(kerrors.APIStatus)
	if !ok {
		return true
	}
	details := status.Status().Details
	if details != nil && details.Kind == "namespaces" {
		return false
	}
	return true
}
