# Hidden Admin Mode — Plan

## Env
`BOT_ADMIN_PASSWORD` (nasel tar `ADMIN_PASS`). Doni nasel tar hidden mode band — admin nehmi active.
Admin fakt `ALLOWED_USERS` madhle.

## Phase 1 — ZALA
- Default locked. Private chat madhe password => message delete, silent 🔓, admin keyboard.
- `/close` kiva "🔒 Close Admin" => lock. State DB settings madhe (restart nantar tikte).
- Admin commands / buttons / menus `db.IsAdminActive` var.
- Locked admin cha message relay madhe "admin la pochla" (swatahla forward nahi; ajun kuthe save hot nahi).
- Registration: Accept nantar 10 ankI mobile type karta yeto (+91/91/0 prefix chalto). Kami/jast ank => parat vicharto.
  Typed number verified nahi: aadhichya account la auto-link nahi, fakt navin account.

## Phase 2 — ZALA
- Locked admin: contact gate / registration madhe normal user.
- Admin notifications `admin_inbox` (Mongo) madhe save; chat madhe fakt unlocked admins na.
- User messages (registered + UNREGISTERED) Inbox madhe save; unlocked admins na forward.
- Limit: eka user che 10 minitat 30 messages. Commands, menu buttons, contact share, registration cha mobile number inbox madhe jaat nahit.
- Admin ne suru kelelya job che navin progress messages lock kelyavar band (Inbox madhe save hot nahit).

## Phase 3 — ZALA
- Panel "Inbox": messages, notifications, progress, replies; filter, unread badge, text reply, file download, link approve / access dya.
- Progress: ek message = ek Inbox entry; edit zala ki tich update. Locked astana Telegram la call nahi.
  Unlock nantar tich job ekach navin chat message madhe chalu rahte.
- Flood wait: sendMessage 429 chi retry_after palto; edit flood chalu astana navin message pathvat nahi;
  final (✅/❌) message wait nantar pathvto (server restart zala tar ha retry rahat nahi).
- Panel reply fakt text (file nahi).

## Test karaycha (Phase 1)
1. /start => normal user menu; /cmd ani admin command chalu nayet.
2. Password => message delete, admin menu.
3. Server restart => admin mode tasach.
4. /close => normal menu; admin command band.
5. Navin account: Accept => 9 ank (error) => 10 ank (account tayar).
6. Navin account: dusryacha registered number type => Share button magto.

## Test karaycha (Phase 2) — admin LOCKED theva
1. Navin (unregistered) account: "hello" + ek photo => user la "admin la pohochla" + popup; DB `admin_inbox` madhe 2 entries.
2. Admin UNLOCK => unregistered user cha message chat madhe forward; reply kela ki user la milto.
3. Server restart (locked) => chat madhe kahi nahi; Inbox madhe notification.
4. Locked admin account unregistered asel tar popup disto.

## Test karaycha (Phase 3)
1. Panel > Inbox: user message disto, badge yeto, Reply user la milto, file download hote.
2. Admin unlocked: userbot download suru kara, /close kara => chat madhle progress thambte, Inbox madhe ekach entry update hote.
3. Parat unlock => chat madhe ekach navin progress message.
4. Link request => "Link approve" button.

## Merge — TG-coursestreamBot-updated
Ghetle: chat admin plan (workers + extra admins), AutoSync web wizard, caption topic rules,
panel varun copy-channel ani pre-download, /adminoff, /cmd "Admin Mode OFF", ADMIN_SESSION_HOURS,
panel OFF button, Inbox delete.
Ghetle nahi (duplicate): tyatli dusri admin-mode ani Inbox implementation (admin_grants, admin_password.go).
Unlock state aata `settings` madhe aahe — deploy nantar ekda password parat taka.
