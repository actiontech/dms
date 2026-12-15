package data_export

import (
	pkgParams "github.com/actiontech/dms/pkg/params"
)

// hiveAuthOrDefault 从 addParams 读取 auth；留空时默认 NONE（对齐 HiveServer2 默认 SASL PLAIN）。
// 该默认值属 CE/EE 共用逻辑，放在非 *_ee 文件以便拆分到社区版 dms。
func hiveAuthOrDefault(addParams pkgParams.Params) string {
	auth := addParams.GetParam("auth").String()
	if auth == "" {
		return "NONE"
	}
	return auth
}
