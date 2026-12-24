import i18n from "../index";

const resources = {
  en: {
    watchlist: {
      exportHint:
        "Export up to 31 days and 10,000 rows of finalized activity. Raw amounts are exact integers. Import numeric columns as text in spreadsheets to preserve precision. Incomplete data cannot be exported.",
      exportRange: "Choose a start at or after {{from}} and an exclusive end at or before {{to}}.",
      useCutoff: "Use latest finalized end time",
      exportGap:
        "Token data is incomplete at block {{block}} ({{time}}). Exclude this block, select transactions only, or try again later.",
      finalizedThrough: "Finalized through block {{block}} ({{through}}).",
      all: "All",
      signIn: "Sign in",
      watchUnknown: "Watch status unavailable",
      fromUTC: "From (UTC, inclusive)",
      toUTC: "To (UTC, exclusive)",
      download: "Download CSV",
      backToAddress: "Back to address",
      watchSignIn: "Sign in to manage this address watch.",
      exportSignIn: "Sign in to export address activity.",
      signInUnavailable: "Sign-in is unavailable on this deployment.",
      downloaded: "CSV download started.",
      retry: "Retry",
    },
  },
  zh: {
    watchlist: {
      exportHint:
        "仅导出已最终确认的完整区间，最多 31 天、10,000 行。金额为精确原始整数。使用电子表格时请将数值列按文本导入，避免精度损失。数据不完整时无法导出。",
      exportRange: "开始时间最早为 {{from}}，结束时间最晚为 {{to}}（不含）。",
      useCutoff: "将结束时间设为最终确认上限",
      exportGap:
        "区块 {{block}}（{{time}}）的代币数据尚不完整。请避开该区块、仅导出普通交易或稍后重试。",
      finalizedThrough: "已最终确认至区块 {{block}}（{{through}}）。",
      all: "全部类型",
      signIn: "登录",
      watchUnknown: "关注状态暂不可用",
      fromUTC: "开始时间（UTC，包含）",
      toUTC: "结束时间（UTC，不包含）",
      download: "下载 CSV",
      backToAddress: "返回地址页",
      watchSignIn: "登录后管理此地址的关注状态。",
      exportSignIn: "登录后导出地址活动。",
      signInUnavailable: "当前部署未启用登录。",
      downloaded: "已开始下载 CSV。",
      retry: "重试",
    },
  },
};

for (const [language, resource] of Object.entries(resources)) {
  i18n.addResourceBundle(language, "translation", resource, true, true);
}
