# 接入 OpenGMS 登录

其他系统可以让用户用 OpenGMS 账号登录。本文说明三种登录方式、在接入系统自己的页面上注册和找回密码的做法，以及要注意的地方。示例系统在 [examples/identity-demo/app.py](examples/identity-demo/app.py)，一个文件，只用 Python 标准库，这些做法都有。

## 1. 三种方式

| 方式 | 用户在哪里输密码 | 适用 |
|---|---|---|
| 跳转登录 | OpenGMS 的登录页 | 所有系统，推荐 |
| 弹出窗口登录 | OpenGMS 的登录页，开在小窗口里 | 不想让用户离开当前页面的系统 |
| 账号密码登录 | 接入系统自己的页面 | 需要运营方单独开通 |

前两种是同一套流程，只是打开登录页的方式不同。用户已经登录 OpenGMS 时不用再输密码。邮箱验证码、找回密码、GitHub 和 Google 登录都在 OpenGMS 的登录页上，接入系统不用另做。

第三种方式下密码经过接入系统的服务器，而且只能用账号密码登录。开通了第三种方式的系统，还可以让用户在它自己的页面上注册和找回密码（第 9 节），用户全程不离开这个系统。

## 2. 登记

向 OpenGMS 运营方提供：

1. 系统名称。会显示在登录页和授权确认页上。
2. 回调地址。可以有多个；登录时用的回调地址必须和登记的完全一致。
3. 标志图片（可选）。PNG、JPEG 或 WebP，不超过 200 KB，正方形，显示为 40 × 40。
4. 系统有没有后端。有后端的拿到 `client_id` 和 `client_secret`；只有前端的只拿到 `client_id`，必须用 PKCE。
5. 要不要在自己的页面上登录、注册、找回密码。

运营方登记后给出 `client_id` 和 `client_secret`。`client_secret` 只能放在服务器上，不能出现在网页或客户端程序里；丢失或泄露时联系运营方更换。

## 3. 地址

服务地址（issuer）是 `https://geomodeling.njnu.edu.cn/ogms-api/oidc`。

| 用途 | 地址 |
|---|---|
| 发现文档 | `{issuer}/.well-known/openid-configuration` |
| 授权入口（浏览器跳转） | `{issuer}/authorize` |
| 换令牌（服务器调用） | `{issuer}/token` |
| 用户信息（服务器调用） | `{issuer}/userinfo` |
| 公钥 | `{issuer}/jwks` |

接入前先在接入系统的服务器上确认能访问发现文档，返回的应当是一段 JSON。访问不到或返回的不是 JSON 时联系运营方。

## 4. 跳转登录

用任何一个 OpenID Connect 客户端库都可以，配置服务地址、`client_id`、`client_secret` 和回调地址。手写的话是三步。

**第一步，跳到授权入口。** 用户点"用 OpenGMS 账号登录"时，生成一个随机的 `state` 存进会话，然后让浏览器跳到：

```
{issuer}/authorize?response_type=code
  &client_id={client_id}
  &redirect_uri={回调地址}
  &scope=openid profile email
  &state={state}
```

用户在 OpenGMS 登录；不是 OpenGMS 自己的系统时，用户还要在确认页上点"允许"。

**第二步，用授权码换令牌。** OpenGMS 让浏览器跳回 `{回调地址}?code=…&state=…`。先核对 `state` 和会话里存的一致，再由服务器发请求：

```
POST {issuer}/token
Authorization: Basic base64(client_id:client_secret)
Content-Type: application/x-www-form-urlencoded

grant_type=authorization_code&code={code}&redirect_uri={回调地址}
```

返回 `access_token`、`id_token`、`refresh_token` 和 `expires_in`，完整的样子见第 10 节。授权码 5 分钟内有效，只能用一次。

用户点了"拒绝"时，跳回的地址里是 `error=access_denied`，没有 `code`。

**第三步，取用户信息。** 两种做法任选一种：

- 用 `{issuer}/jwks` 的公钥验 `id_token` 的签名（RS256），并核对 `iss` 是服务地址、`aud` 是自己的 `client_id`、`exp` 没有过期。
- 带着 `Authorization: Bearer {access_token}` 请求 `{issuer}/userinfo`。

拿到用户信息后建立自己的登录会话。

## 5. 用户信息

| 字段 | 内容 | 需要的 scope |
|---|---|---|
| `sub` | OpenGMS 的用户 ID，不会变 | `openid` |
| `preferred_username` | 用户名。从旧系统导入、还没选用户名的账号没有这一项 | `profile` |
| `name` | 显示名称 | `profile` |
| `legacy_user_id` | 这个账号在旧 OpenGMS 用户服务器里的用户 ID。个别账号没有这一项，不要假定它一定存在 | `profile` |
| `email`、`email_verified` | 邮箱和它是否验证过 | `email` |

对应自己库里的用户时，用 `sub` 作为标识，不要用邮箱或用户名，这两项用户可以改。系统里已有按旧用户 ID 存的数据时，先按 `legacy_user_id` 找，找不到再按 `sub` 新建。

## 6. 令牌的有效期

- 访问令牌和 ID 令牌：1 小时。
- 刷新令牌：30 天。每用一次换一个新的，旧的作废：

```
POST {issuer}/token
grant_type=refresh_token&refresh_token={refresh_token}
```

只需要知道"用户是谁"的系统，登录时取一次用户信息、建立自己的会话就够了，不需要保存和刷新令牌。

## 7. 弹出窗口登录

流程和跳转登录相同，区别在浏览器这一侧：

1. 原页面用 `window.open` 打开一个小窗口（建议 480 × 680），地址是本系统里发起登录的那个地址。
2. 小窗口里走完第 4 节的三步，最后回到本系统的回调页。
3. 回调页建立会话后，通知原页面并关掉自己。
4. 原页面收到通知后刷新。

```js
// 原页面
var win = window.open("/login?popup=1", "ogms-login", "width=480,height=680");
if (!win) location.href = "/login";            // 弹窗被拦时退回整页跳转
var ch = new BroadcastChannel("ogms-login");
ch.onmessage = function () { ch.close(); location.reload(); };

// 回调页（小窗口里）
new BroadcastChannel("ogms-login").postMessage("done");
window.close();
```

要注意的地方：

- `window.open` 必须在用户点击的处理函数里直接调用，否则浏览器会拦。
- 通知用 `BroadcastChannel`。它只在同一个站点的页面之间传消息，不依赖 `window.opener`。
- 不要把 OpenGMS 的登录页放进 `iframe`。

## 8. 账号密码登录

只有登记时开通了这种方式的系统可以用。用户在接入系统自己的表单里输 OpenGMS 的用户名（或邮箱）和密码，接入系统的服务器发请求：

```
POST {issuer}/token
Authorization: Basic base64(client_id:client_secret)
Content-Type: application/x-www-form-urlencoded

grant_type=password&username={用户名或邮箱}&password={密码}&scope=openid profile email
```

成功时返回的内容和第 4 节第二步相同，之后取用户信息的做法也相同。

| 返回 | 含义 |
|---|---|
| 400，`invalid_grant` | 账号或密码错误 |
| 429，`invalid_grant` | 这个账号失败次数过多，过一段时间再试 |
| 400，`unauthorized_client` | 这个系统没有开通账号密码方式 |
| 401，`invalid_client` | `client_id` 或 `client_secret` 不对 |

接入系统要做到：

1. 登录表单的页面和提交都走 HTTPS。
2. 密码只用来转交这一次，不保存，不写进日志，不出现在报错信息里。
3. 由服务器调用 `/token`，不要从浏览器里直接调用，否则 `client_secret` 会暴露。
4. 页面上提供注册和找回密码的入口：按第 9 节在自己的页面上做，或者让用户走跳转登录，在 OpenGMS 的登录页上完成。

## 9. 在自己的页面上注册、找回密码

开通了账号密码登录的系统可以用。注册出来的是 OpenGMS 账号，在 OpenGMS 和所有接入系统上通用。三个接口都由接入系统的服务器调用，认证方式和 `/token` 相同（HTTP Basic 带 `client_id` 和 `client_secret`），内容是表单格式。

### 9.1 发验证码

注册和找回密码都要先验证邮箱。验证码由 OpenGMS 发到用户的邮箱，发件人是 OpenGMS，信里写明是在哪个系统上操作的。

```
POST {issuer}/account/email-code

email={邮箱}&purpose=signup&user_ip={用户浏览器的地址}
```

| 参数 | 说明 |
|---|---|
| `email` | 用户填的邮箱 |
| `purpose` | `signup` 注册，`reset` 找回密码 |
| `user_ip` | 用户浏览器的地址。用来限制同一来源要验证码的次数；不带时整个系统算作一个来源，上限更容易用完 |
| `lang` | 邮件的语言，`zh`（默认）或 `en` |

成功时返回 202 和 `{"resend_after": 60, "expires_in": 600}`：60 秒后才能再要，验证码 10 分钟内有效。

这个接口不透露邮箱有没有注册过。注册时邮箱已有账号，或者找回密码时邮箱没有账号，同样返回 202，用户收到的是一封说明情况的邮件，里面没有验证码。页面上统一提示"验证码已发到邮箱"即可。

### 9.2 注册

```
POST {issuer}/account/signup

email={邮箱}&code={验证码}&username={用户名}&password={密码}&agree=true
```

| 参数 | 说明 |
|---|---|
| `username` | 用户名，全平台唯一 |
| `password` | 至少 8 位，同时有英文字母和数字 |
| `agree` | 用户勾选了同意 OpenGMS 的用户协议和隐私政策时传 `true`。注册页上要有这个勾选项和两个链接：用户协议 `https://geomodeling.njnu.edu.cn/next/terms`，隐私政策 `https://geomodeling.njnu.edu.cn/next/privacy` |
| `display_name` | 显示名称，可选，不填时用用户名 |

成功时返回 201，内容和第 4 节第二步相同（`access_token`、`id_token`、`refresh_token`）。用户注册完就是已登录状态，不用再输一次密码。

### 9.3 找回密码

先用 `purpose=reset` 发验证码，然后：

```
POST {issuer}/account/password-reset

email={邮箱}&code={验证码}&new_password={新密码}
```

新密码的规则和注册时相同。成功时返回 200 和令牌，用户直接登录。旧密码立即失效。

### 9.4 出错时

返回的格式和 `/token` 一样：`error` 是错误码，`error_description` 是可以直接显示给用户的说明。

| 返回 | 含义 |
|---|---|
| 400，`code_invalid` | 验证码不对或已过期。连续输错多次后这个验证码作废，要重新获取 |
| 422，`username_invalid` | 用户名不符合规则，说明里写了原因 |
| 409，`user_exists` | 用户名已被占用 |
| 409，`email_exists` | 这个邮箱已经有账号 |
| 422，`terms_required` | 没有传 `agree=true` |
| 422，`password_invalid` | 密码不符合规则：至少 8 位，同时有英文字母和数字。这时验证码没有用掉，改好密码可以直接再提交 |
| 429，`too_soon` | 60 秒内重复要验证码，响应头 `Retry-After` 是还要等的秒数 |
| 429，`too_many_codes` | 验证码要得太频繁，过一段时间再试 |
| 503，`mail_unavailable` | 邮件暂时发不出去，稍后再试 |
| 400，`unauthorized_client` | 这个系统没有开通 |

第 8 节对接入系统的四条要求在这里同样适用。

## 10. 返回示例

下面是各接口实际返回的样子，可以照着造数据，在接入真实服务之前先测自己的代码。令牌和个人信息换成了示意值，格式和字段与真实返回一致。

### 10.1 换令牌成功

授权码换令牌、刷新、账号密码登录、注册（状态码 201）、找回密码，成功时返回的都是这个结构。状态码 200，响应头带 `Cache-Control: no-store`。

```json
{
  "access_token": "eyJhbGciOiJSUzI1NiIsImtpZCI6ImtleV8w…",
  "token_type": "Bearer",
  "expires_in": 3600,
  "scope": "openid profile email",
  "id_token": "eyJhbGciOiJSUzI1NiIsImtpZCI6ImtleV8w…",
  "refresh_token": "TCeSDrVjFzqwX0aB3kLmN9pQ…"
}
```

- `access_token`、`id_token` 是 JWT，三段用点连接，各有七八百个字符。
- `refresh_token` 是一串 43 个字符的随机字符串，不是 JWT。
- `expires_in` 的单位是秒。

### 10.2 ID 令牌里的内容

`id_token` 的头部：

```json
{ "alg": "RS256", "kid": "key_01JEXAMPLE0000000000000000", "typ": "JWT" }
```

`id_token` 的内容：

```json
{
  "iss": "https://geomodeling.njnu.edu.cn/ogms-api/oidc",
  "aud": "ogc_0123456789abcdef",
  "iat": 1796826164,
  "exp": 1796829764,
  "auth_time": 1796826164,
  "sub": "usr_01JEXAMPLE0000000000000000",
  "name": "张三",
  "preferred_username": "zhangsan",
  "legacy_user_id": "00000000-0000-4000-8000-000000000001",
  "email": "zhangsan@example.com",
  "email_verified": true
}
```

`aud` 是接入系统自己的 `client_id`。`iat`、`exp`、`auth_time` 是以秒计的时间戳。授权入口带了 `nonce` 参数时，这里会原样带回 `nonce`。

自己造的令牌不是 OpenGMS 签的，用 OpenGMS 的公钥验不过。造数据测试时，要么用自己的密钥签并让代码读自己的公钥，要么走 10.3 的用户信息接口。

### 10.3 用户信息

`GET {issuer}/userinfo`，带 `Authorization: Bearer {access_token}`。状态码 200：

```json
{
  "sub": "usr_01JEXAMPLE0000000000000000",
  "name": "张三",
  "preferred_username": "zhangsan",
  "legacy_user_id": "00000000-0000-4000-8000-000000000001",
  "email": "zhangsan@example.com",
  "email_verified": true
}
```

返回哪些字段取决于登录时要的 `scope`：只要了 `openid` 时只有 `sub`；加了 `profile` 才有 `name`、`preferred_username`、`legacy_user_id`；加了 `email` 才有后两项。测试时建议再造一份没有 `legacy_user_id` 的和一份没有 `preferred_username` 的，这两项不是每个账号都有。

访问令牌不对或已过期时，状态码 401：

```json
{ "error": "invalid_token" }
```

### 10.4 出错时

换令牌和账号接口出错时都是这个结构，`error` 是错误码，`error_description` 是中文说明：

```json
{ "error": "invalid_grant", "error_description": "账号或密码错误" }
```

| 情况 | 状态码 | `error` | `error_description` |
|---|---|---|---|
| 授权码不对、用过了或过期了 | 400 | `invalid_grant` | 授权码不对、已用过或已过期 |
| 刷新令牌不对、作废了或过期了 | 400 | `invalid_grant` | 刷新令牌不对、已作废或已过期 |
| 账号或密码错误 | 400 | `invalid_grant` | 账号或密码错误 |
| `client_id` 或 `client_secret` 不对 | 401 | `invalid_client` | 接入系统认证失败 |

注册、找回密码的错误码见 9.4。

### 10.5 公钥

`GET {issuer}/jwks`，自己验 `id_token` 签名时用。按 `id_token` 头部的 `kid` 找对应的那一把：

```json
{
  "keys": [
    { "kty": "RSA", "use": "sig", "alg": "RS256", "kid": "key_01JEXAMPLE0000000000000000", "n": "sM8SXSVJRX…", "e": "AQAB" }
  ]
}
```

公钥以后可能更换，`keys` 里可能同时有新旧几把。不要把公钥写死在代码里，按 `kid` 找不到时重新取一次。

## 11. 运行示例系统

```
OGMS_ISSUER=https://geomodeling.njnu.edu.cn/ogms-api/oidc \
OGMS_CLIENT_ID=… OGMS_CLIENT_SECRET=… \
python3 docs/examples/identity-demo/app.py
```

示例系统监听 `http://localhost:9999`，回调地址是 `http://localhost:9999/cb`，登记时要填这个地址。
