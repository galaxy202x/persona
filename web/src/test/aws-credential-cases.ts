// What people paste as an AWS access key, for the unit tests (AwsCredentials.test.tsx) and the browser ones
// (e2e/ui/aws-credentials.spec.ts). Every key is made up.
import type { AwsProblem } from "../views/settings/integrations/awsCredentials";

export const ID = "AKIAFAKECSV000000003";
export const SECRET = "FAKECSVSECRET0000000000000000003/pqr+98=";
export const ID_2 = "AKIAFAKECSV000000004";
export const SECRET_2 = "FAKECSVSECRET0000000000000000004+xyz/12=";
export const TEMPORARY_ID = "ASIAFAKESTS000000005";
export const TOKEN = "FAKESESSIONTOKEN000/abc+def==";
export const SAVED = `[default]\naws_access_key_id = ${ID}\naws_secret_access_key = ${SECRET}`;

const HEADER = "Access key ID,Secret access key";
const KEY_LINE = `aws_access_key_id = ${ID}`;
const SECRET_LINE = `aws_secret_access_key = ${SECRET}`;
const INI = `[default]\n${KEY_LINE}\n${SECRET_LINE}\n`;
const EXPORTS = `export AWS_ACCESS_KEY_ID=${ID}\nexport AWS_SECRET_ACCESS_KEY=${SECRET}\n`;

/** Pasted into either field, each fills both, and `SAVED` is what is sent. */
export const SPLIT: Record<string, string> = {
  "two bare lines": `${ID}\n${SECRET}`,
  "two bare lines, CRLF and blank ones around": `\r\n${ID}\r\n${SECRET}\r\n\r\n`,
  "two bare lines, the secret first": `${SECRET}\n${ID}\n`,
  "two bare lines run together": `${ID}${SECRET}`,
  "two bare lines run together, the secret first": `${SECRET}${ID}`,
  "two values and a space": `${ID} ${SECRET}`,
  "two values and a tab": `${ID}\t${SECRET}`,
  "a CSV": `${HEADER}\n${ID},${SECRET}\n`,
  "a CSV with a byte order mark and CRLF": `\ufeff${HEADER}\r\n${ID},${SECRET}\r\n`,
  "a CSV in quotes, with a byte order mark and CRLF": `\ufeff"Access key ID","Secret access key"\r\n"${ID}","${SECRET}"\r\n`,
  "a CSV's row alone": `${ID},${SECRET}`,
  "a CSV with tabs": `Access key ID\tSecret access key\r\n${ID}\t${SECRET}\r\n`,
  "a CSV without its line break": `${HEADER}${ID},${SECRET}`,
  "a CSV with a space for its line break": `${HEADER} ${ID},${SECRET}`,
  "a CSV in quotes without its line break": `"Access key ID","Secret access key""${ID}","${SECRET}"`,
  "an INI account": INI,
  "an INI account with CRLF, a byte order mark and a comment": `\ufeff# ${HEADER}\r\n${INI.replaceAll("\n", "\r\n")}`,
  "an INI account with another name and a region": `[profile prod]\n${KEY_LINE}\n${SECRET_LINE}\nregion = us-east-1\n`,
  "an INI account without a name": `${KEY_LINE}\n${SECRET_LINE}`,
  "an INI account with spaces for its line breaks": INI.trim().replaceAll("\n", " "),
  "an INI account without its line breaks": `${INI}region = us-east-1`.replaceAll("\n", ""),
  "an INI account in double quotes": `[default]\naws_access_key_id = "${ID}"\naws_secret_access_key = "${SECRET}"\n`,
  "an INI account in single quotes": `[default]\naws_access_key_id='${ID}'\naws_secret_access_key='${SECRET}'\n`,
  "export lines": EXPORTS,
  "export lines in quotes": `export AWS_ACCESS_KEY_ID="${ID}"\nexport AWS_SECRET_ACCESS_KEY="${SECRET}"\n`,
  "export lines with spaces for their line breaks": EXPORTS.trim().replaceAll("\n", " "),
  "export lines without their line breaks": EXPORTS.replaceAll("\n", ""),
  "export commands on one line": `export AWS_ACCESS_KEY_ID=${ID} && export AWS_SECRET_ACCESS_KEY=${SECRET};`,
};

/** Pasted into either field, each says this and fills nothing. */
export const REFUSED: Record<string, { text: string; code: AwsProblem["code"] }> = {
  "a CSV's header alone": { text: `${HEADER}\r\n`, code: "none" },
  "words": { text: "not a key at all", code: "none" },
  "a CSV with two rows": { text: `${HEADER}\n${ID},${SECRET}\n${ID_2},${SECRET_2}\n`, code: "multiple" },
  "two key ids and one secret": { text: `${ID}\n${ID_2}\n${SECRET}`, code: "multiple" },
  "one key id and two secrets": { text: `${ID}\n${SECRET}\n${SECRET_2}`, code: "multiple" },
  "two INI accounts": { text: `${INI}\n[ops]\naws_access_key_id = ${ID_2}\naws_secret_access_key = ${SECRET_2}\n`, code: "multiple" },
  "two INI accounts without line breaks": { text: `${INI}[ops]aws_access_key_id = ${ID_2}aws_secret_access_key = ${SECRET_2}`.replaceAll("\n", ""), code: "multiple" },
  "a key id and a secret of two INI accounts": { text: `[a]\n${KEY_LINE}\n[b]\n${SECRET_LINE}\n`, code: "multiple" },
  "a temporary key's CSV": { text: `${HEADER}\n${TEMPORARY_ID},${SECRET}`, code: "session" },
  "an INI account with a session token": { text: `[default]\naws_access_key_id = ${TEMPORARY_ID}\n${SECRET_LINE}\naws_session_token = ${TOKEN}\n`, code: "session" },
  "the old five-column CSV": { text: `User name,Password,${HEADER},Console login link\nops-bot,FakePass#1,${ID},${SECRET},https://example.com/console`, code: "extra" },
  "an INI account and a CSV row": { text: `[default]\n${KEY_LINE}\n${ID},${SECRET}`, code: "extra" },
  "a CSV with a secret cut short": { text: `${HEADER}\n${ID},${SECRET.slice(0, 30)}`, code: "secret_format" },
  "a CSV with a key id cut short": { text: `${HEADER}\n${ID.slice(0, 12)},${SECRET}`, code: "id_format" },
  "an INI account with a secret cut short": { text: `[default]\n${KEY_LINE}\naws_secret_access_key = ${SECRET.slice(0, 30)}`, code: "secret_format" },
  "an INI account with a key id cut short": { text: `[default]\naws_access_key_id = ${ID.slice(0, 12)}\n${SECRET_LINE}`, code: "id_format" },
  "an INI account with neither value": { text: "[default]\naws_access_key_id =\naws_secret_access_key =\n", code: "none" },
};

/** One key without the other: it fills its own field at most, and Save says which is missing. */
export const ONLY_ID: Record<string, string> = {
  "in a CSV": `${HEADER}\n${ID},\n`,
  "in an INI account": `[default]\n${KEY_LINE}\n`,
  "in an INI account with an empty secret": `[default]\n${KEY_LINE}\naws_secret_access_key =\n`,
  "in an export line": `export AWS_ACCESS_KEY_ID=${ID}\n`,
  "in quotes": `"${ID}"`,
};
export const ONLY_SECRET: Record<string, string> = {
  "in a CSV": `${HEADER}\n,${SECRET}\n`,
  "in an INI account": `[default]\n${SECRET_LINE}\n`,
  "in an export line": `export AWS_SECRET_ACCESS_KEY='${SECRET}'\n`,
  "in quotes": `"${SECRET}"`,
};

const TWO = `# ${HEADER}\n${INI}\n[ops]\naws_access_key_id = ${ID_2}\naws_secret_access_key = ${SECRET_2}\nregion = eu-west-1`;

/** The text of a credentials file that is sent as it is, with the accounts the extension has then. */
export const FILES: Record<string, { text: string; accounts: string[] }> = {
  "two accounts, with a comment that names the CSV's columns": { text: TWO, accounts: ["default", "ops"] },
  "a temporary key with its session token": { text: `[profile sso]\naws_access_key_id=${TEMPORARY_ID}\naws_secret_access_key=${SECRET}\naws_session_token=${TOKEN}`, accounts: ["sso"] },
  "one account without a name": { text: `${KEY_LINE}\n${SECRET_LINE}`, accounts: ["default"] },
};

/** The text of a credentials file that is not sent, with what is said. */
export const FILES_REFUSED: Record<string, { text: string; problem: AwsProblem }> = {
  "two bare lines": { text: `${ID}\n${SECRET}`, problem: { code: "ini_line", line: 1 } },
  "two values and a space": { text: `${ID} ${SECRET}`, problem: { code: "ini_line", line: 1 } },
  "two values and a tab": { text: `${ID}\t${SECRET}`, problem: { code: "ini_line", line: 1 } },
  "a key id alone": { text: ID, problem: { code: "ini_line", line: 1 } },
  "a secret alone": { text: SECRET, problem: { code: "ini_line", line: 1 } },
  "a CSV": { text: `${HEADER}\n${ID},${SECRET}`, problem: { code: "ini_line", line: 1 } },
  "an account without its line breaks": { text: INI.replaceAll("\n", ""), problem: { code: "ini_line", line: 1 } },
  "an account with spaces for its line breaks": { text: INI.trim().replaceAll("\n", " "), problem: { code: "ini_line", line: 1 } },
  "export lines": { text: EXPORTS, problem: { code: "ini_line", line: 1 } },
  "values in quotes": { text: `[default]\naws_access_key_id = "${ID}"\naws_secret_access_key = "${SECRET}"`, problem: { code: "ini_quotes", account: 1 } },
  "no secret": { text: `[default]\n${KEY_LINE}`, problem: { code: "ini_missing_secret", account: 1 } },
  "no key id": { text: `[default]\n${SECRET_LINE}`, problem: { code: "ini_missing_id", account: 1 } },
  "a second account without a secret": { text: `${INI}[ops]\naws_access_key_id = ${ID_2}`, problem: { code: "ini_missing_secret", account: 2 } },
  "a second account with only its name": { text: `${INI}[ops]\n`, problem: { code: "ini_missing_both", account: 2 } },
  "a temporary key without its token": { text: `[default]\naws_access_key_id = ${TEMPORARY_ID}\n${SECRET_LINE}`, problem: { code: "ini_missing_token", account: 1 } },
  "a token broken over two lines": { text: `[default]\naws_access_key_id = ${TEMPORARY_ID}\n${SECRET_LINE}\naws_session_token = ${"A".repeat(60)}\n${"B".repeat(50)}==`, problem: { code: "ini_line", line: 5 } },
  "a secret cut short": { text: `[default]\n${KEY_LINE}\naws_secret_access_key = ${SECRET.slice(0, 30)}`, problem: { code: "ini_secret_format", account: 1 } },
  "a comment after a value": { text: `[default]\n${KEY_LINE} # mine\n${SECRET_LINE}`, problem: { code: "ini_id_format", account: 1 } },
  "a name the extension drops": { text: `[my account]\n${KEY_LINE}\n${SECRET_LINE}`, problem: { code: "ini_name", account: 1 } },
  "one name twice, in two spellings": { text: `[Ops]\n${KEY_LINE}\n${SECRET_LINE}\n[ops]\naws_access_key_id = ${ID_2}\naws_secret_access_key = ${SECRET_2}`, problem: { code: "ini_duplicate", account: 2 } },
  "comments alone": { text: "# nothing here\n; nor here", problem: { code: "ini_none" } },
};
