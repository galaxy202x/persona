// Whether an extension may open a link. On its own because the charts read this alone, in a file fetched ahead at idle:
// how the other extension views are read is in extension-ui-read.ts, which loads with them.

function hasCtrlOrSpace(url: string): boolean {
  for (let i = 0; i < url.length; i++) {
    const c = url.charCodeAt(i);
    if (c <= 0x20 || c === 0x7f) return true;
  }
  return /\s/.test(url);
}

/** Only credential-free https links with an explicit authority and host open (the hub checks too). */
export function isHttps(url?: string): boolean {
  if (!url || hasCtrlOrSpace(url) || !/^https:\/\//i.test(url)) return false;
  const auth = url.slice(8).split(/[/?#]/, 1)[0];
  if (!auth || auth.includes("@") || auth.includes("\\")) return false;
  try {
    const u = new URL(url);
    return u.protocol === "https:" && u.hostname !== "" && u.username === "" && u.password === "";
  } catch {
    return false;
  }
}
