package data_export

import (
	"testing"

	pkgParams "github.com/actiontech/dms/pkg/params"
)

// TestHiveAuthOrDefault 验证 NewHiveConn 在 auth 留空时默认 NONE（对齐 HiveServer2 SASL PLAIN）
// 需求引用：AC-DMS-HIVE-001
func TestHiveAuthOrDefault(t *testing.T) {
	cases := []struct {
		desc string
		in   pkgParams.Params
		want string
	}{
		{"nil params defaults to NONE", nil, "NONE"},
		{"empty params defaults to NONE", pkgParams.Params{}, "NONE"},
		{"empty auth value defaults to NONE", pkgParams.Params{&pkgParams.Param{Key: "auth", Value: "", Type: pkgParams.ParamTypeString}}, "NONE"},
		{"explicit NONE preserved", pkgParams.Params{&pkgParams.Param{Key: "auth", Value: "NONE", Type: pkgParams.ParamTypeString}}, "NONE"},
		{"explicit NOSASL preserved", pkgParams.Params{&pkgParams.Param{Key: "auth", Value: "NOSASL", Type: pkgParams.ParamTypeString}}, "NOSASL"},
		{"explicit LDAP preserved", pkgParams.Params{&pkgParams.Param{Key: "auth", Value: "LDAP", Type: pkgParams.ParamTypeString}}, "LDAP"},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			got := hiveAuthOrDefault(c.in)
			if got != c.want {
				t.Errorf("hiveAuthOrDefault() = %q, want %q", got, c.want)
			}
		})
	}
}
