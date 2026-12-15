// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package models

import (
	"bytes"
	"encoding/json"

	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

func jsonEncode(v any) []byte {
	b, err := json.MarshalIndent(v, "", "    ")
	if err != nil {
		log.PanicErrorf(err, "encode to json failed")
	}
	return b
}

func jsonDecode(v any, b []byte) error {
	// Store 的持久记录均为对象。解码 null 到结构体会保留原值且不报错。
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		return errors.New("unexpected null metadata record")
	}
	if err := json.Unmarshal(b, v); err != nil {
		return errors.Trace(err)
	}
	return nil
}
