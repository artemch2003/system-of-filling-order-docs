import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";

export async function checkInboundReplay({ admin, owner, companyId, project, baseURL }) {
  assert.equal(new URL(baseURL).hostname, "127.0.0.1");
  assert.match(project, /^of-acceptance-/);
  const token = process.env.ACCEPTANCE_WEBHOOK_TOKEN;
  assert.ok(token, "Start the educational stack through qa/acceptance/run.sh");
  const receiver = "receiver@example.test";
  const sender = "sender@example.test";
  const settings = await admin.post("/api/v1/inbound/settings", {
    data: { enabled: true, receive_address: receiver },
  });
  assert.equal(settings.status(), 200);
  const companyPath = `/api/v1/inbound/companies/${encodeURIComponent(companyId)}`;
  const configured = await owner.post(companyPath, {
    data: { enabled: true, sender_email: sender, receive_address: receiver },
  });
  assert.equal(configured.status(), 200);

  const content = Buffer.from("sample A100: 10\n");
  const providerId = "edu-acceptance-message";
  const message = {
    message_id: providerId,
    envelope: { from: sender, to: receiver },
    plain: "Учебная заявка A100",
    attachments: [{ file_name: "order.txt", content_type: "text/plain", content: content.toString("base64") }],
  };
  async function deliver() {
    const response = await fetch(new URL("/api/v1/inbound/webhook", baseURL), {
      method: "POST",
      headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
      body: JSON.stringify(message),
    });
    assert.equal(response.status, 200);
    assert.deepEqual(await response.json(), { ok: true });
  }
  await Promise.all([deliver(), deliver()]);
  await deliver();
  const result = await owner.get(`${companyPath}/messages`);
  assert.equal(result.status(), 200);
  const messages = (await result.json()).messages.filter(m => m.provider_message_id === providerId);
  assert.equal(messages.length, 1);
  const [delivered] = messages;
  assert.equal(delivered.status, "received");
  assert.equal(delivered.attachment_count, 1);
  assert.ok(Array.isArray(delivered.attachments), "The company inbox must list the attachment");
  assert.equal(delivered.attachments.length, 1);
  const [attachment] = delivered.attachments;
  assert.equal(attachment.name, "order.txt");
  assert.equal(attachment.size, content.length);
  const messagePath = `${companyPath}/messages/${encodeURIComponent(delivered.id)}`;
  const details = await owner.get(messagePath);
  assert.equal(details.status(), 200);
  const detail = await details.json();
  assert.equal(detail.provider_message_id, providerId);
  assert.equal(detail.body_text, message.plain);
  assert.deepEqual(detail.attachments, delivered.attachments);
  const download = await owner.get(`${messagePath}/files/${encodeURIComponent(attachment.id)}`);
  assert.equal(download.status(), 200);
  assert.deepEqual(await download.body(), content);

  const db = execFileSync("docker", ["ps", "-q", "--filter", `label=com.docker.compose.project=${project}`,
    "--filter", "label=com.docker.compose.service=inbound-postgres"], { encoding: "utf8" }).trim();
  assert.match(db, /^[a-f0-9]+$/);
  const counts = execFileSync("docker", ["exec", db, "psql", "-XAt", "-v", "ON_ERROR_STOP=1",
    "-U", "order_fill_inbound", "-d", "order_fill_inbound", "-c",
    "SELECT count(DISTINCT m.id),count(a.id) FROM inbound_message m LEFT JOIN inbound_attachment a ON a.message_id=m.id WHERE m.provider_message_id='edu-acceptance-message'"],
    { encoding: "utf8" }).trim();
  assert.equal(counts, "1|1");
  console.log("5 PASS: concurrent HTTP deliveries and replay returned 200; SQL 1 mail / 1 attachment; downloaded bytes match.");
}
