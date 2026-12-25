// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package models

import (
	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

// 停服记录与 Proxy 元数据同版写入。仅保存校验摘要，重新登记进程前必须清除。
type ProxyStop struct {
	ClusterIdentity
	Receipt    string `json:"receipt"`
	Token      string `json:"token"`
	Boot       string `json:"boot"`
	Epoch      int64  `json:"admission_epoch"`
	Digest     string `json:"admission_digest"`
	Credential string `json:"credential_digest"`
	At         int64  `json:"stopped_at_ms"`
	Revision   int64  `json:"admission_revision"`
}

func (p *Proxy) StoppedFor(id ClusterIdentity) bool {
	if p == nil || p.Stopped == nil {
		return false
	}
	x := p.Stopped
	receipt, err := uuid.Parse(x.Receipt)
	return err == nil && receipt.Version() == 7 && receipt.String() == x.Receipt && id.Validate() == nil && x.ClusterIdentity == id && x.Token != "" && x.Token == p.Token && x.Boot != "" && x.Boot == p.StartTime && x.Epoch > 0 && x.Epoch == p.AdmissionEpoch && x.Revision > 0 && x.At > 0 && x.Receipt != "" && len(x.Credential) == 64 && x.Credential == p.StopDigest && len(x.Digest) == 64 && x.Digest == p.AdmissionDigest && p.ControlProtocol == LeaseProtocol && p.ProductName == id.Name && !p.ReinitRequired
}

type Proxy struct {
	SlotMoveProtocol int        `json:"slot_move_protocol,omitempty"`
	Stopped          *ProxyStop `json:"managed_stop,omitempty"`
	AdmissionEpoch   int64      `json:"admission_epoch,omitempty"`
	AdmissionDigest  string     `json:"admission_digest,omitempty"`
	FailoverProtocol int        `json:"failover_protocol,omitempty"`
	ControlProtocol  int        `json:"control_protocol,omitempty"`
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
