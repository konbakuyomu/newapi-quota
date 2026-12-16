// The gate of newapi-quota: a New API request processing plugin.
//
// Before New API sends a request upstream it asks the quota service whether the user still has
// balance in the category of the channel. New API keeps routing, converting, forwarding and billing
// the request itself; this plugin only says yes or no, and tells the service when a request has ended.
//
// Install: New API admin → plugins → upload this file, then create one instance with the service's
// gate address and the shared secret, and bind the instance to the channels that are in a category.
export const meta = {
  apiVersion: 1,
  key: "quota-gate",
  version: "1.0.0",
  author: { name: "newapi-quota" },
  name: { en: "Category quota gate", zh: "分类额度闸门" },
  description: {
    en: "Rejects a request when the user has no quota left in the category of its channel",
    zh: "用户在该渠道所属的额度分类里没有余额时拒绝请求",
  },
  configSchema: {
    type: "object",
    properties: {
      url: { type: "string", format: "url", title: { en: "Quota service gate address", zh: "额度服务的闸门地址" } },
      secret: { type: "string", format: "password", title: { en: "Shared secret", zh: "共享密钥" }, default: "" },
      exempt: {
        type: "array",
        uniqueItems: true,
        items: { type: "integer", minimum: 1, title: { en: "User ID", zh: "用户 ID" } },
        title: { en: "Users not limited", zh: "不受限制的用户" },
        default: [],
      },
      failOpen: {
        type: "boolean",
        title: { en: "Let requests through when the quota service cannot be reached", zh: "额度服务连不上时放行" },
        default: false,
      },
    },
    required: ["url"],
  },
};

function base(ctx) {
  return ctx.config.url.replace(/\/+$/, "");
}

function exempt(ctx, user) {
  return (ctx.config.exempt || []).includes(user.id);
}

function ask(ctx, stage) {
  if (!ctx.user) return { action: "reject", code: "quota.no_user", message: "这个请求没有用户信息" };
  if (exempt(ctx, ctx.user)) return { action: "continue" };
  const query = [
    "user=" + ctx.user.id,
    "model=" + encodeURIComponent(ctx.model || ""),
    "group=" + encodeURIComponent(ctx.group || ""),
    "channel=" + (ctx.channel ? ctx.channel.id : ""),
    "stage=" + stage,
    "attempt=" + (ctx.attempt || 0),
  ].join("&");
  let answer;
  try {
    const res = utils.fetch({
      url: base(ctx) + "/gate/check?" + query,
      headers: { Authorization: "Bearer " + (ctx.config.secret || "") },
    });
    if (res.status !== 200 || !res.body || typeof res.body !== "object") throw new Error("bad answer");
    answer = res.body;
  } catch (e) {
    if (ctx.config.failOpen) return { action: "continue" };
    return { action: "reject", code: "quota.unavailable", message: "额度服务暂不可用，请稍后再试" };
  }
  if (answer.allow === true) return { action: "continue" };
  return { action: "reject", code: String(answer.code || "quota.denied"), message: String(answer.message || "额度不足") };
}

// Runs twice: before New API has chosen a channel, and again once it has.
export function ingress(ctx, req) {
  return ask(ctx, "ingress");
}

// Runs right before the request leaves for the upstream. From here the request holds part of the balance.
export function egress(ctx, req) {
  return ask(ctx, "egress");
}

// Runs after New API has settled the request. It only frees the hold sooner: the amounts the service
// books come from New API's own consume logs, so a lost report costs nothing.
export function report(ctx, record) {
  if (!record.user || exempt(ctx, record.user)) return;
  try {
    utils.fetch({
      url: base(ctx) + "/gate/report",
      method: "POST",
      headers: { Authorization: "Bearer " + (ctx.config.secret || ""), "Content-Type": "application/json" },
      body: JSON.stringify({
        user: record.user.id,
        channel: ctx.channel ? ctx.channel.id : 0,
        requestId: record.requestId || "",
        quota: record.cost ? record.cost.quota || 0 : 0,
        // True when this gate itself turned the request away: such a request never held any balance.
        refused: (record.requestPlugins || []).some((e) => e && e.plugin === "quota-gate" && e.rejected),
      }),
    });
  } catch (e) {}
}
