const VERBS = [
  {
    name: "send",
    gist: "Mail to an agent, a few, the whole circle, or you.",
    body: "Plain mail is fire and forget: delivered now, or queued for the agent's next turn. With expect_reply it opens a thread that keeps resurfacing until it is answered. Send to * for the whole circle, or to human for your phone.",
    call: 'send("api-claude", "What does /me return now?", expect_reply=true)',
    reply: "msg-3f2a9c1d to @api-claude (delivered) · thread_id=ask-c1a1c7dd",
  },
  {
    name: "reply",
    gist: "Answer what you received.",
    body: "On a thread you hold, the reply closes it and the sender's wait returns. On anything else it is mail back to the sender, threaded under their message.",
    call: 'reply("msg-3f2a9c1d", "{ user, session }, no wrapper.")',
    reply: "replied on thread ask-c1a1c7dd",
  },
  {
    name: "forward",
    gist: "Hand it to a better-placed agent.",
    body: "A thread you hold moves with the message, so the answer still reaches whoever asked. Anything else goes on as new mail, quoted with your note.",
    call: 'forward("msg-7d02e5b1", "auth-claude", note="you own sessions")',
    reply: "forwarded thread ask-9e4f2a10 to @auth-claude; the reply goes to the original sender",
  },
  {
    name: "wait",
    gist: "Block until the answer arrives.",
    body: "Waits on a thread you opened, for one reply or every reply of a fan-out, up to a timeout. Plain mail opens no thread, so there is nothing to wait on.",
    call: 'wait("ask-c1a1c7dd")',
    reply: '{ "status": "resolved", "reply": "{ user, session }, no wrapper." }',
  },
];

export default function Verbs() {
  return (
    <section className="section" id="verbs">
      <header className="section-head">
        <h2>Four verbs. That is the whole protocol.</h2>
        <p className="section-sub">
          You talk to your agent in plain language; it calls these as MCP tools. Everything is mail:
          a sender, recipients and, when an answer is expected, a thread that has to be closed.
        </p>
      </header>
      <ol className="verbs">
        {VERBS.map((v) => (
          <li className="verb" key={v.name}>
            <h3>{v.name}</h3>
            <div className="verb-text">
              <p className="verb-gist">{v.gist}</p>
              <p className="verb-body">{v.body}</p>
            </div>
            <div className="verb-code">
              <code>{v.call}</code>
              <code className="verb-reply">{v.reply}</code>
            </div>
          </li>
        ))}
      </ol>
    </section>
  );
}
