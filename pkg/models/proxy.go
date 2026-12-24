// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package models

import "github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"

type Proxy struct {
	AdmissionEpoch   int64  `json:"admission_epoch,omitempty"`
	AdmissionDigest  string `json:"admission_digest,omitempty"`
	FailoverProtocol int    `json:"failover_protocol,omitempty"`
	ControlProtocol  int    `json:"control_protocol,omitempty"`
	// 每次启动生成独立的退出凭证，纳管时只公布摘要。旧版本没有此字段。
	StopDigest     string            `json:"stop_digest,omitempty"`
	AdminTLS       *tlsconfig.Status `json:"admin_tls,omitempty"`
	TLS            *tlsconfig.Status `json:"tls,omitempty"`
	ReinitRequired bool              `json:"reinit_required,omitempty"`
	Id             int               `json:"id,omitempty"`
	Token          string            `json:"token"`
	TokenPinned    bool              `json:"token_pinned,omitempty"`
	StartTime      string            `json:"start_time"`
	AdminAddr      string            `json:"admin_addr"`

	ProtoType string `json:"proto_type"`
	ProxyAddr string `json:"proxy_addr"`

	ProductName string `json:"product_name"`

	Pid int    `json:"pid"`
	Pwd string `json:"pwd"`
	Sys string `json:"sys"`

	Hostname   string `json:"hostname"`
	DataCenter string `json:"datacenter"`
}

func (p *Proxy) Encode() []byte {
	return jsonEncode(p)
}
