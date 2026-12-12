package main

import _ "embed"

// 登录前只使用编译时嵌入的公开图标，不能通过可配置的静态目录绕过认证。
//
//go:embed assets/brand/logo-light.svg
var loginLogo string

//go:embed assets/favicon.ico
var loginFavicon []byte

// 仅在启用管理账号且无有效会话时返回，不加载权限内的静态资源。
var loginPage = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>登录 · KibiKV Console</title>
<link rel="icon" href="/favicon.ico?v=kibikv-1" type="image/x-icon">
<style>
*{box-sizing:border-box}body{margin:0;min-height:100dvh;display:grid;place-items:center;background:#f4f6f9;color:#16243a;font:15px system-ui,sans-serif}
main{width:min(416px,94%);padding:40px 36px;background:white;border:1px solid #dce3eb;border-radius:14px;box-shadow:0 12px 44px #1a376411}
.brand{display:flex;align-items:center;gap:14px;color:#52667a;font-size:14px;font-weight:560}
.brand svg{width:min(148px,56%);height:auto;display:block}
.brand span{border-left:1px solid #d9e3eb;padding-left:14px}
h1{font-size:24px;margin:32px 0 24px}label{display:block;margin:16px 0 6px;font-size:14px}
input,button{width:100%;font:inherit;border-radius:7px;padding:11px 12px;border:1px solid #bbc8d7}
input:focus-visible,button:focus-visible{outline:3px solid #adccff;outline-offset:2px}
button{background:#1659bc;color:white;border-color:transparent;cursor:pointer;font-weight:600;margin-top:24px}button:disabled{opacity:.6}
p{color:#ac342a;line-height:1.5;margin:12px 0 0;font-size:14px}p:empty{display:none}
</style>
</head><body><main>
<div class="brand">` + loginLogo + `<span>Console</span></div>
<h1>登录运维控制台</h1>
<form><label for="user">管理账号</label><input id="user" name="user" autocomplete="username" required autofocus maxlength="64">
<label for="password">密码</label><input id="password" name="password" autocomplete="current-password" required type="password" maxlength="256">
<p role="alert"></p><button type="submit">登录</button></form>
<script>
const form=document.querySelector('form'), btn=form.querySelector('button'), msg=form.querySelector('p');
form.addEventListener('submit',async event=>{
    event.preventDefault();
    if(!window.isSecureContext){msg.textContent='请使用 HTTPS 打开控制台。';return}
    btn.disabled=true;msg.textContent='';
    try{
        const result=await fetch('/console/login',{method:'POST',headers:{'Content-Type':'application/json','X-Codis-Console':'1'},
            body:JSON.stringify({name:form.elements.user.value,password:form.elements.password.value})});
        if(result.ok){history.replaceState(null,'','/'+location.hash);location.reload();return}
        msg.textContent=result.status===429?'请求过多，请稍后再试。':'登录失败，请核对账号与密码。';
    }catch{msg.textContent='连接失败，请稍后重试。'}
    finally{btn.disabled=false;form.elements.password.value=''}
});
</script></main></body></html>`
