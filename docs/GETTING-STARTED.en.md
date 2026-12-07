# Helico user guide

Look up configuration and features here when you need them. On first use, the pet checks whether an agent is installed and usable, then asks whether to configure task sources. To check again, open **Help → Check your setup** at the bottom left.

## Agent installation and sign-in

Open [**Settings → External agents**](helico:settings/agents) to check installation, enabled state and readiness. Agents can use their own account or a compatible model provider; the setup check shows what your agent needs.

![Installed and ready agents in External agents settings](assets/guide/agents-ready.en.png)

- To use the agent's own account: run the sign-in command on that row in a terminal, then click **Scan again**.
- Listed under **Available to install**: click **Install in terminal**, or run the install command yourself, then click **Scan again**.
- To use a model provider: configure a compatible provider as described below. If it is already configured in the agent itself, follow the setup check's confirmation prompt.

### Projects and agents on an SSH server or WSL 2

Open **Settings → Backend location** and choose a Linux server you can reach with noninteractive SSH. On Windows you can also choose a WSL 2 distro. Helico restarts after the switch, then uses the target environment's project directories, Git, and agents.

- Helico automatically deploys the backend for x64 or arm64 Linux. On first connection, it uses Node 24 or later with npm and npx from the target when available. Otherwise it downloads and verifies a pinned distribution on the target. If the target cannot download it, the desktop supplies the same archive from its cache or the network. If deployment fails, Helico uses the local backend and shows the reason in Backend location settings.
- Each place has its own tasks, conversations and settings, separate from the other's; switching back brings the earlier ones back.
- Keep Awake requires the local backend.

## Model providers

**Skip this when the agent uses its own account.** Add one for a coding plan such as Volcengine Ark, Zhipu GLM or Kimi, or to let OpenCode, Pi or DeepSeek Harness answer.

In [**Settings → Accounts and Providers → API Key**](helico:settings/model-providers), click **Add provider**, pick a plan, paste the API key, select the agents that use it, and click **Save and test**. A ✓ on every line means it works. Cursor cannot use a provider.

![Plan, name and API key fields in Model providers settings](assets/guide/provider.en.png)

Open the agent’s details in **Settings → Agents** and choose a **Default model**. The menu groups models by the signed-in account and service provider. Conversations, tasks, and routines inherit the agent default unless you choose a specific model in that workflow. In a conversation, the next message uses the new source and retains the earlier messages as context.

**A local proxy (CLIProxyAPI and the like)**: pick **CLIProxyAPI**; its addresses are filled in for the default port 8317. Use one of the keys under `access.api-keys` in its config, then click **Fetch models from the endpoints**. For another proxy pick **Custom**: Claude Code needs the Anthropic endpoint, Codex the Responses endpoint, and OpenCode takes any. Where the endpoint does not say how large a model is, enter its real limits in the **Context** and **Max output** columns of the model table; tick **Images** for a model that reads them.

Using Claude, Gemini or other subscription accounts through a proxy may break their terms and get them banned, more so when left running unattended or with several conversations at once. CLIProxyAPI keeps helico's own small requests, such as titles and translations, off it by default (**Titles, translations and commit messages**); if the proxy tells clients apart by their headers, set them under **Extra request headers**.

## Multiple accounts

**Optional,** for Claude Code and Codex only.

In [**Settings → Accounts and Providers → Accounts**](helico:settings/accounts), click **Add Claude Code account** (or Codex), then **Add and sign in**, finish in the terminal below and click **Make active**. When an account runs out, the conversation moves on to the next one by default.

![Account switching and the add account control](assets/guide/accounts.en.png)

## Task sources

1. In [**Settings → Plugins**](helico:settings/plugins), open **Recommended** and click **Install plugin** to download GitHub, Jira, or another source plugin.
2. Open **Settings → Integrations → the source's name**, fill in the site and filters, click **Sign in** with your token, and turn on **Sync work items**.
3. In **Work items** in the sidebar, click **Sync now**, then **Import task** on an issue.

![First-party Go plugins in Plugins settings](assets/guide/plugins.en.png)

| Source | What you need |
|---|---|
| GitHub | Personal access token and a search query (add `label:bug` for bugs only) |
| Jira | Site, sign-in email, API token and JQL |
| Linear | Personal API key |
| ZenTao | RESTful API v1 URL (such as `https://zentao.company.com/zentao/api.php/v1`), token and product ID |
| PingCode | Personal access token with the `pcp:read:pjm:project` and `pcp:read:pjm:workitem` scopes |

For PingCode Cloud, enter your team site. Helico sends API requests to `https://open.pingcode.com/v2`. For self-hosted PingCode, enter `https://your-domain/open`. Paste your personal access token into Helico’s sign-in prompt, add one or more projects by name, and choose **Done**. Turn on **Sync work items** to see the results under **Work items** in the sidebar. To change projects, select **Sign in again**. [Using personal access tokens](https://open.pingcode.com/#api-%E4%BD%BF%E7%94%A8%E4%B8%AA%E4%BA%BA%E8%AE%BF%E9%97%AE%E4%BB%A4%E7%89%8C)

For a platform outside the recommendations, use **Install from another source** with a GitHub repository or a local ZIP. To write your own, see the Go plugin SDK.

## Let colleagues ask on Slack, Feishu or DingTalk

Put an agent on Slack and colleagues can mention it in a channel. It answers from the projects you pick: where a feature lives, what an error means. It changes no code and reaches nothing else on this computer.

1. On the **Agents** page create an agent, pick **On a chat platform** at the top, say in its Instructions what it answers and how long its answers run, and save. Such an agent answers only on chat platforms: it has no skills or MCP servers to set and does not appear in your own conversations or delegations.
2. **Chat platforms** now shows below. Click **Add Slack** and follow the five steps:
   - Open Slack's app page, choose **Paste a manifest**, paste the manifest helico gives you, create the app and install it to the workspace.
   - Enter two tokens: the App-Level Token (Basic Information → App-Level Tokens, scope `connections:write`) and the Bot User OAuth Token (OAuth & Permissions).
   - Pick the projects it may read. It reads only files of Git repositories that `.gitignore` does not ignore; files like `.env` and keys are withheld.
   - Enter the member IDs and channel IDs that may ask. Anyone else only gets “no access”.
   - Set how many questions each person, and everyone together, may ask a day.
3. Once the state reads “Connected”, `/invite` the app to the channel and mention it. It marks the message with 👀 and answers in a thread under it; mention it again to go on. Screenshots are read, other files are not.

Worth knowing:

- With no model provider picked for the agent, colleagues' questions spend your current Claude Code account.
- Questions asked while the computer is off or asleep are not received, and the platform does not send them again.
- When someone else asks in the same thread, it does not remember what the first person asked: each has a context of their own.
- Who asked what, which files it read and what it answered are all under **Questions** in the same place.

### On Feishu

The steps are the same; click **Add 飞书**. What differs is making the app and finding IDs:

- In the Feishu developer console, create a custom app and add the Bot feature. Under Permissions & Scopes → Batch import/export scopes, paste the scopes helico gives you, then publish a version.
- Enter the App ID and App Secret from Credentials & Basic Info and save. Once the state reads “Connected”, go back to Events & Callbacks in the console, choose to receive events through a persistent connection, add the Message received event, and publish another version. Feishu saves a persistent connection only once one is open, so save in helico first.
- Feishu shows member IDs and group IDs nowhere. Add the bot to the group and have the colleague mention it once: anyone not yet allowed gets a reply with their ID (starting `ou_`) and the group's (starting `oc_`) to put on the allow list.
- In a group it answers as a topic; mention it again inside the topic to go on.

On Lark, Feishu's international edition, click **Add Lark**: the steps are the same as Feishu's, with the app made in the Lark developer console (open.larksuite.com).

### On DingTalk

The steps are the same; click **Add 钉钉**. What differs:

- In the DingTalk developer console, create an internal app, add the Robot feature with Stream mode as its message receiving mode, and publish the robot. Under Permissions, apply for the permission to send messages as an internal robot (it is needed to read screenshots and to answer slowly), then publish a version.
- Enter the Client ID and Client Secret from the app's credentials and save; wait for “Connected”.
- Member IDs are the userIds of the address book, shown in a member's details in the admin console. Group IDs (starting `cid`) are shown nowhere: have the colleague mention the robot once and take them from the “no access” reply.
- A DingTalk robot can neither answer in a thread nor add 👀: its answer is a new message in the group that mentions the asker, and each mention is a new question that does not remember the last. In a direct message it remembers what came before.

## Features

Look up these features when the relevant situation comes up.

### Handoff

Out of quota, or want another agent to carry on? Click the agent's name at the bottom left of the input box, pick another, add a note and click **Hand off**. The new agent gets the chat history and keeps working in the same folder.

![The agent menu in the conversation composer](assets/guide/handoff.en.png)

### Cross-conversation references

To build on an earlier discussion, type `@` in the composer, select **Conversations**, and find one by title, project, or agent. Select it and describe what to do. The current agent can read the referenced history as needed and keeps working in its current folder. Click a referenced title in a sent message to open the original conversation.

The Conversations category requires **Let Agents read your helico records** in [Settings → Permissions](helico:settings/permissions). Enabling provides the reading tools from the agent's next start; disabling blocks reads immediately. Handoff changes the agent working on the current conversation; a conversation reference adds source material.

### Scheduling: send when quota resets, or at a set time

1. Write your message in the input box.
2. Click the **clock** button at the bottom right of the input box.
3. Choose **When quota resets** or **At a specific time**.
4. Confirm.

![The schedule message menu](assets/guide/schedule.en.png)

| You can also schedule | Where |
|---|---|
| A task | The clock button on the task's toolbar |
| Approving a plan | **Schedule approval** on the plan card |
| View, reschedule or cancel | "N schedules" in the status bar, or **Up next** in the Overview |

When it is due, the agent runs unattended in the mode shown in the popover; **Change in settings** picks another. Nothing runs while the computer sleeps; turn on **Keep computer awake** from the coffee cup in the status bar.

### Split view: two conversations side by side

| To | Do this |
|---|---|
| Open a split | Right-click another conversation → **Open in right split pane**; or ⌘-click it; or drag it onto the chat |
| Move focus | ⌘1 for the left pane, ⌘2 for the right |
| Resize | Drag the divider between them |
| Put away / bring back | ⌘\ |

![The option to open a conversation in the right split pane](assets/guide/split.en.png)

Each side has its own input, progress and approvals.

### Helper and translation

Select part of a reply and right-click:

- **Ask helper**: opens on the right with a light model and its own context, to explain or dig in without touching the main conversation.
- **Translate**: translates just the selection. When a reply is in another language, a **Translate** button under it translates the whole reply.

![Helper and translation actions on selected text](assets/guide/helper.en.png)

| Setting | Where |
|---|---|
| Language to translate into, auto-translate, model used for translation | [**Settings → Conversations**](helico:settings/conversation) |

![Translation options in Conversations settings](assets/guide/translate.en.png)

### Color themes and photo backgrounds

Open [**Settings → Appearance**](helico:settings/appearance), then **Theme**. Choose Light, Dark or System and select a color theme. Warm orange, Misty blue, Frost gray, Ivory, Soft purple, Forest green, Jade, Rose, Amber and Graphite each include light and dark variants.

Under **Photo background**, choose a JPEG, PNG or WebP image up to 20 MB and 40 megapixels. The photo covers the entire workspace, including the sidebar and main content area. Adjust the overlay, blur and image fit as needed. A compressed copy stays on this device and continues working if the original file moves. **No background** pauses the photo; **Remove photo** deletes the saved copy. Resetting the color group also clears the photo.

**Cover** fills the window while preserving the image proportions and crops the excess. **Contain** shows the entire photo, with the current theme color filling any gaps. The background stays within the window as it resizes, without changing page dimensions or content scrolling.

The old gradient backgrounds have been removed. Existing gradient selections return to no background while keeping the palette and other preferences.

### Also worth knowing

| Feature | How |
|---|---|
| To-dos | Agents note what you need to do later; tick them off in the inspector's **To-dos** tab |
| Conversation groups | **Group and sort** on the sidebar's **Conversations**: by project, agent or run status |
| Keeps running | Agents run in a background process; closing the window does not stop them |

You can open this guide any time from **Help → User guide** at the bottom left.
