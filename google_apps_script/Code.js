/**
 * 🐝 WASP Engine — Task Intake Web App & Google Chat Integration (Google Apps Script)
 * 100% Free • Zero Google Cloud Billing Required • Native Google Workspace
 *
 * Supports TWO interfaces:
 * 1. Dashboard API (doPost): task creation for listed team emails.
 * 2. Google Chat App (onMessage / onCardClick): Interactive Card v2 in Google Chat Spaces.
 */

// Notion Master Tasks Database ID
const NOTION_DATABASE_ID = "3fff1bcff9b881be9e4fd3df8f014a52";


const GoogleAccountId = "diviyanshmodi@gcmconventschool.in"
// ============================================================================
// 1. ACCESS CONTROL
// ============================================================================
// Light-touch gate: writes are accepted from the emails listed in the Script
// Property DASHBOARD_EMAILS (comma separated). Unset means writes are refused.
// The email is not verified, so anyone who knows a listed address can write.
function isAuthorized_(supplied) {
  const allowed = (PropertiesService.getScriptProperties().getProperty("DASHBOARD_EMAILS") || "")
    .toLowerCase().split(",").map(function (e) { return e.trim(); }).filter(Boolean);
  return allowed.indexOf(String(supplied || "").trim().toLowerCase()) !== -1;
}

/**
 * Web App GET: no public intake form. Tasks are raised from the dashboard.
 */
function doGet() {
  return ContentService.createTextOutput("Raise tasks from the team dashboard.");
}

/**
 * Creates a task for the dashboard (private: callers must be authorised first)
 */
function createTaskFromWeb_(data) {
  const notionToken = PropertiesService.getScriptProperties().getProperty("NOTION_TOKEN");
  if (!notionToken) {
    throw new Error("NOTION_TOKEN is not configured in Script Properties!");
  }

  const properties = {
    "Task Name": { title: [{ text: { content: data.title || "Untitled Task" } }] },
    "Priority": { select: { name: data.priority || "P2 - High" } },
    "Status": { status: { name: "To Do" } },
    "Complexity": { select: { name: data.complexity || "⭐⭐⭐ 3 - Moderate" } },
    "Due Date": { date: { start: data.dueDate || Utilities.formatDate(new Date(), "GMT+05:30", "yyyy-MM-dd") } },
    "Task Details": { rich_text: [{ text: { content: data.notes || "Raised via Web Intake Form" } }] }
  };
  if (data.category) {
    properties["Category"] = { select: { name: data.category } };
  }
  if (data.estimatedHours) {
    properties["Estimated Hours"] = { number: parseFloat(data.estimatedHours) };
  }
  let assigneeWarning = null;
  if (data.assignee && data.assignee !== "Unassigned") {
    const lookup = findNotionUserIdByName(notionToken, data.assignee);
    if (lookup.id) {
      properties["Assignee"] = { people: [{ id: lookup.id }] };
    } else {
      assigneeWarning = lookup.warning;
    }
  }

  const payload = {
    parent: { database_id: NOTION_DATABASE_ID },
    properties: properties,
    icon: { type: "emoji", emoji: "🎯" }
  };

  const response = UrlFetchApp.fetch("https://api.notion.com/v1/pages", {
    method: "post",
    contentType: "application/json",
    headers: {
      "Authorization": "Bearer " + notionToken,
      "Notion-Version": "2022-06-28"
    },
    payload: JSON.stringify(payload),
    muteHttpExceptions: true
  });

  const resData = JSON.parse(response.getContentText());
  if (response.getResponseCode() >= 400) {
    throw new Error(resData.message || response.getContentText());
  }

  triggerDashboardRebuild();
  const result = { id: resData.id, url: resData.url || ("https://notion.so/" + resData.id.replace(/-/g, "")) };
  if (assigneeWarning) result.assignee_warning = assigneeWarning;
  return result;
}

/**
 * Resolves a Notion user ID for an assignee name. Returns { id } or { id: null, warning }.
 * The task is still created when no match is found; the warning explains why.
 *
 * Lookup order:
 *   1. Script Property ASSIGNEE_IDS — JSON map of dashboard name → Notion user ID,
 *      e.g. {"karanveer":"<uuid>","Diviyansh Modi":"<uuid>"}. Works without any
 *      extra integration capability.
 *   2. Notion users API (needs the integration's "Read user information" capability).
 *      Matches exact name first, then a name that starts with / contains the input.
 *   3. People already assigned to tasks in the database (same capability needed for names).
 */
function findNotionUserIdByName(notionToken, name) {
  const target = normalizeName(name);

  try {
    const mapRaw = PropertiesService.getScriptProperties().getProperty("ASSIGNEE_IDS");
    if (mapRaw) {
      const map = JSON.parse(mapRaw);
      const key = Object.keys(map).find(k => normalizeName(k) === target);
      if (key) return { id: map[key] };
    }
  } catch (e) {
    console.warn("ASSIGNEE_IDS is not valid JSON: " + e);
  }

  const candidates = {};
  let apiError = null;

  try {
    let cursor = null;
    do {
      const url = "https://api.notion.com/v1/users?page_size=100" + (cursor ? "&start_cursor=" + cursor : "");
      const resp = UrlFetchApp.fetch(url, { method: "get", headers: notionHeaders(notionToken), muteHttpExceptions: true });
      const body = JSON.parse(resp.getContentText());
      if (resp.getResponseCode() >= 400) {
        apiError = "Notion users API " + resp.getResponseCode() + ": " + (body.message || body.code || "error");
        break;
      }
      (body.results || []).forEach(u => { if (u.type === "person" && u.name) candidates[u.name] = u.id; });
      cursor = body.has_more ? body.next_cursor : null;
    } while (cursor);
  } catch (e) {
    apiError = "Notion users API failed: " + e;
  }

  // Also learn from people already assigned to tasks (covers guests not listed by /users)
  try {
    const resp = UrlFetchApp.fetch("https://api.notion.com/v1/databases/" + NOTION_DATABASE_ID + "/query", {
      method: "post",
      contentType: "application/json",
      headers: notionHeaders(notionToken),
      payload: JSON.stringify({ page_size: 100, filter: { property: "Assignee", people: { is_not_empty: true } } }),
      muteHttpExceptions: true
    });
    if (resp.getResponseCode() < 400) {
      (JSON.parse(resp.getContentText()).results || []).forEach(pg => {
        const people = (pg.properties && pg.properties["Assignee"] && pg.properties["Assignee"].people) || [];
        people.forEach(p => { if (p.name) candidates[p.name] = p.id; });
      });
    }
  } catch (e) {
    console.warn("Assignee lookup via tasks failed: " + e);
  }

  const names = Object.keys(candidates);
  const exact = names.find(n => normalizeName(n) === target);
  const partial = exact || names.find(n => normalizeName(n).startsWith(target)) || names.find(n => normalizeName(n).indexOf(target) !== -1);
  if (partial) return { id: candidates[partial] };

  let warning = "Assignee \"" + name + "\" not found in Notion, so it was left empty.";
  if (apiError) warning += " " + apiError + " (enable \"Read user information including email addresses\" on the Notion integration, or set the ASSIGNEE_IDS Script Property).";
  else warning += " Known names: " + (names.length ? names.join(", ") : "none") + ".";
  return { id: null, warning: warning };
}

function normalizeName(n) {
  return String(n || "").trim().toLowerCase().replace(/\s+/g, " ");
}

function notionHeaders(notionToken) {
  return { "Authorization": "Bearer " + notionToken, "Notion-Version": "2022-06-28" };
}

/**
 * Optional: asks GitHub Actions to re-export docs/data.json so the Pages
 * dashboard picks up new tasks without waiting for the 6-hour cron.
 * Needs Script Properties GITHUB_TOKEN (fine-grained, "Contents: write" on the repo)
 * and GITHUB_REPO (e.g. "owner/notion-task-tracker"). Silently skipped if unset.
 */
function triggerDashboardRebuild() {
  const props = PropertiesService.getScriptProperties();
  const ghToken = props.getProperty("GITHUB_TOKEN");
  const ghRepo = props.getProperty("GITHUB_REPO");
  if (!ghToken || !ghRepo) return;
  try {
    UrlFetchApp.fetch("https://api.github.com/repos/" + ghRepo + "/dispatches", {
      method: "post",
      contentType: "application/json",
      headers: { "Authorization": "Bearer " + ghToken, "Accept": "application/vnd.github+json" },
      payload: JSON.stringify({ event_type: "notion-sync" }),
      muteHttpExceptions: true
    });
  } catch (e) {
    console.warn("Dashboard rebuild trigger failed: " + e);
  }
}

function jsonResponse(obj) {
  return ContentService.createTextOutput(JSON.stringify(obj)).setMimeType(ContentService.MimeType.JSON);
}

// ============================================================================
// 2. GOOGLE CHAT BOT HANDLERS (onMessage / onCardClick)
// ============================================================================

/**
 * Triggered when a user mentions or sends a message to the bot in Google Chat.
 */
function onMessage(event) {
  const rawText = (event.message && (event.message.argumentText || event.message.text)) || "";
  const cleanTitle = rawText.replace(/@\S+/g, "").replace(/^(task|create|new|add)\s*/i, "").trim();
  const defaultTitle = cleanTitle || "New Deliverable";
  
  const due = new Date();
  due.setDate(due.getDate() + 2);
  const defaultDueDate = Utilities.formatDate(due, "GMT+05:30", "yyyy-MM-dd");

  return {
    cardsV2: [{
      cardId: "wasp_intake_form_" + Date.now(),
      card: {
        header: {
          title: "📝 Raise Deliverable in Notion",
          subtitle: "WASP Engine • Interactive Intake Form",
          imageUrl: "https://cdn-icons-png.flaticon.com/512/3596/3596091.png",
          imageType: "CIRCLE"
        },
        sections: [{
          header: "Task Configuration",
          widgets: [
            {
              textInput: {
                name: "task_title",
                label: "Deliverable Title",
                type: "SINGLE_LINE",
                value: defaultTitle
              }
            },
            {
              selectionInput: {
                name: "priority",
                label: "Priority Tier",
                type: "DROPDOWN",
                items: [
                  { text: "🔴 P1 - Urgent (24h SLA)", value: "P1 - Urgent" },
                  { text: "🟠 P2 - High (48h SLA)", value: "P2 - High", selected: true },
                  { text: "🟡 P3 - Medium (Sprint SLA)", value: "P3 - Medium" },
                  { text: "🔵 P4 - Low (Backlog SLA)", value: "P4 - Low" }
                ]
              }
            },
            {
              selectionInput: {
                name: "complexity",
                label: "Complexity Sizing",
                type: "DROPDOWN",
                items: [
                  { text: "⭐ 1 - Trivial (<1h)", value: "⭐ 1 - Trivial" },
                  { text: "⭐⭐ 2 - Simple (1-4h)", value: "⭐⭐ 2 - Simple" },
                  { text: "⭐⭐⭐ 3 - Moderate (1-2d)", value: "⭐⭐⭐ 3 - Moderate", selected: true },
                  { text: "⭐⭐⭐⭐ 4 - Complex (3-5d)", value: "⭐⭐⭐⭐ 4 - Complex" },
                  { text: "⭐⭐⭐⭐⭐ 5 - Epic (>1w)", value: "⭐⭐⭐⭐⭐ 5 - Epic" }
                ]
              }
            },
            {
              textInput: {
                name: "due_date",
                label: "Target Due Date (YYYY-MM-DD)",
                type: "SINGLE_LINE",
                value: defaultDueDate
              }
            },
            {
              textInput: {
                name: "notes",
                label: "Notes / Definition of Done",
                type: "MULTIPLE_LINE",
                value: "Raised via Google Chat Space."
              }
            },
            {
              buttonList: {
                buttons: [{
                  text: "SUBMIT TO NOTION",
                  color: { red: 0.1, green: 0.72, blue: 0.45, alpha: 1.0 },
                  onClick: {
                    action: {
                      actionMethodName: "createTaskInNotion"
                    }
                  }
                }]
              }
            }
          ]
        }]
      }
    }]
  };
}

/**
 * Triggered when a user clicks a button or submits a card form in Google Chat.
 */
function onCardClick(event) {
  const actionName = event.action && event.action.actionMethodName;
  if (actionName === "createTaskInNotion") {
    return handleTaskCreation(event);
  }
  return { text: "Action received." };
}

/**
 * Creates the task in Notion database and responds with confirmation card in Google Chat.
 */
function handleTaskCreation(event) {
  const formInputs = (event.common && event.common.formInputs) || {};
  const title = (formInputs.task_title && formInputs.task_title.stringInputs && formInputs.task_title.stringInputs.value[0]) || "Untitled Deliverable";
  const priority = (formInputs.priority && formInputs.priority.stringInputs && formInputs.priority.stringInputs.value[0]) || "P2 - High";
  const complexity = (formInputs.complexity && formInputs.complexity.stringInputs && formInputs.complexity.stringInputs.value[0]) || "⭐⭐⭐ 3 - Moderate";
  const dueDate = (formInputs.due_date && formInputs.due_date.stringInputs && formInputs.due_date.stringInputs.value[0]) || Utilities.formatDate(new Date(), "GMT+05:30", "yyyy-MM-dd");
  const notes = (formInputs.notes && formInputs.notes.stringInputs && formInputs.notes.stringInputs.value[0]) || "Raised via Google Chat";
  const sender = (event.user && event.user.displayName) || "Team Member";

  const notionToken = PropertiesService.getScriptProperties().getProperty("NOTION_TOKEN");
  if (!notionToken) {
    return {
      text: "⚠️ Notion Token not found! Please set NOTION_TOKEN in Script Properties at script.google.com."
    };
  }

  const payload = {
    parent: { database_id: NOTION_DATABASE_ID },
    properties: {
      "Task Name": {
        title: [{ text: { content: title } }]
      },
      "Priority": {
        select: { name: priority }
      },
      "Status": {
        status: { name: "To Do" }
      },
      "Complexity": {
        select: { name: complexity }
      },
      "Due Date": {
        date: { start: dueDate }
      },
      "Task Details": {
        rich_text: [{ text: { content: "Author: " + sender + " • " + notes } }]
      }
    },
    icon: {
      type: "emoji",
      emoji: "🎯"
    }
  };

  const options = {
    method: "post",
    contentType: "application/json",
    headers: {
      "Authorization": "Bearer " + notionToken,
      "Notion-Version": "2022-06-28"
    },
    payload: JSON.stringify(payload),
    muteHttpExceptions: true
  };

  try {
    const response = UrlFetchApp.fetch("https://api.notion.com/v1/pages", options);
    const resData = JSON.parse(response.getContentText());
    
    if (response.getResponseCode() >= 400) {
      return {
        text: "❌ Failed to create task in Notion: " + (resData.message || response.getContentText())
      };
    }

    const pageUrl = resData.url || ("https://notion.so/" + resData.id.replace(/-/g, ""));

    return {
      cardsV2: [{
        cardId: "task_success_" + Date.now(),
        card: {
          header: {
            title: "✅ Deliverable Created in Notion!",
            subtitle: "WASP Master Database Updated",
            imageUrl: "https://cdn-icons-png.flaticon.com/512/190/190411.png",
            imageType: "CIRCLE"
          },
          sections: [{
            widgets: [
              {
                decoratedText: {
                  topLabel: "Deliverable Name",
                  text: "<b>" + title + "</b>",
                  icon: { knownIcon: "DESCRIPTION" }
                }
              },
              {
                decoratedText: {
                  topLabel: "Priority & Sizing",
                  text: priority + " • " + complexity + " • Due: " + dueDate,
                  icon: { knownIcon: "STAR" }
                }
              },
              {
                buttonList: {
                  buttons: [{
                    text: "OPEN IN NOTION",
                    color: { red: 0.14, green: 0.51, blue: 0.89, alpha: 1.0 },
                    onClick: {
                      openLink: { url: pageUrl }
                    }
                  }]
                }
              }
            ]
          }]
        }
      }]
    };
  } catch (err) {
    return {
      text: "❌ Error calling Notion API: " + err.toString()
    };
  }
}

/**
 * Web App HTTP POST Entry Point (doPost)
 * Handles Google Chat Bot HTTP endpoint events (MESSAGE, CARD_CLICKED, ADDED_TO_SPACE)
 * if configured with the Web App URL in Google Cloud Console.
 */
function doPost(e) {
  try {
    let postData = {};
    if (e && e.postData && e.postData.contents) {
      postData = JSON.parse(e.postData.contents);
    }
    
    let responseObj = { text: "🐝 WASP Engine ready." };

    // Dashboard calls send the signed-in email in the body; Google Chat sends it as
    // ?key=... on the endpoint URL configured in Google Cloud Console.
    const supplied = postData.action ? postData.email : (e && e.parameter && e.parameter.key);
    if (!isAuthorized_(supplied)) {
      return jsonResponse({ status: "error", message: "Not authorised: this email is not on the team list.", text: "Not authorised." });
    }

    // Handle single task creation from the GitHub Pages dashboard intake modal
    if (postData.action === "create_task") {
      try {
        const result = createTaskFromWeb_(postData.task || {});
        return jsonResponse({ status: "success", id: result.id, url: result.url, assignee_warning: result.assignee_warning || null });
      } catch (err) {
        return jsonResponse({ status: "error", message: err.message || String(err) });
      }
    }

    // Handle Subtask Decomposition API from GitHub Pages Dashboard
    if (postData.action === "decompose_task" || postData.action === "create_subtasks") {
      const parentId = postData.parent_id;
      const subtasks = postData.subtasks || [];
      const parentTitle = postData.parent_title || "Deliverable";
      const notionToken = PropertiesService.getScriptProperties().getProperty("NOTION_TOKEN");

      if (!notionToken) {
        return ContentService.createTextOutput(JSON.stringify({ status: "error", message: "NOTION_TOKEN missing in Script Properties" }))
          .setMimeType(ContentService.MimeType.JSON);
      }

      const created = [];
      let totalHours = 0;

      for (let i = 0; i < subtasks.length; i++) {
        const st = subtasks[i];
        const hours = parseFloat(st.estimated_hours || 2.5);
        totalHours += hours;

        const payload = {
          parent: { database_id: NOTION_DATABASE_ID },
          properties: {
            "Task Name": { title: [{ text: { content: st.title } }] },
            "Priority": { select: { name: st.priority || "P2 - High" } },
            "Status": { status: { name: "To Do" } },
            "Complexity": { select: { name: st.complexity || "⭐⭐ 2 - Simple" } },
            "Estimated Hours": { number: hours },
            "Team / Pod": { select: { name: st.team || "Backend" } },
            "Parent Task": { relation: [{ id: parentId }] },
            "Task Details": { rich_text: [{ text: { content: "🎯 Criteria: " + (st.acceptance_criteria || "") } }] }
          },
          icon: { type: "emoji", emoji: "🔹" }
        };

        const opt = {
          method: "post",
          contentType: "application/json",
          headers: {
            "Authorization": "Bearer " + notionToken,
            "Notion-Version": "2022-06-28"
          },
          payload: JSON.stringify(payload),
          muteHttpExceptions: true
        };
        const resp = UrlFetchApp.fetch("https://api.notion.com/v1/pages", opt);
        const respBody = JSON.parse(resp.getContentText());
        if (resp.getResponseCode() >= 400) {
          return jsonResponse({
            status: "error",
            message: "Subtask \"" + st.title + "\" failed: " + (respBody.message || resp.getContentText()),
            created_count: created.length
          });
        }
        created.push(respBody);
      }

      // Update parent task hours & complexity
      let compStr = "⭐⭐⭐ 3 - Moderate";
      if (totalHours >= 25) compStr = "⭐⭐⭐⭐⭐ 5 - Epic";
      else if (totalHours >= 15) compStr = "⭐⭐⭐⭐ 4 - Complex";
      else if (totalHours <= 4) compStr = "⭐ 1 - Trivial";
      else if (totalHours <= 10) compStr = "⭐⭐ 2 - Simple";

      const parentUpdatePayload = {
        properties: {
          "Estimated Hours": { number: totalHours },
          "Complexity": { select: { name: compStr } }
        }
      };
      UrlFetchApp.fetch("https://api.notion.com/v1/pages/" + parentId.replace(/-/g, ""), {
        method: "patch",
        contentType: "application/json",
        headers: {
          "Authorization": "Bearer " + notionToken,
          "Notion-Version": "2022-06-28"
        },
        payload: JSON.stringify(parentUpdatePayload),
        muteHttpExceptions: true
      });

      triggerDashboardRebuild();

      return ContentService.createTextOutput(JSON.stringify({
        status: "success",
        parent_id: parentId,
        parent_title: parentTitle,
        total_hours: totalHours,
        complexity: compStr,
        created_count: created.length
      })).setMimeType(ContentService.MimeType.JSON);
    }

    // Handle Google Chat HTTP Bot Event Types
    if (postData.type === "MESSAGE") {
      responseObj = onMessage(postData);
    } else if (postData.type === "CARD_CLICKED") {
      responseObj = onCardClick(postData);
    } else if (postData.type === "ADDED_TO_SPACE") {
      responseObj = { text: "👋 Thank you for adding WASP Task Tracker! Mention @WASP to raise tasks directly into Notion." };
    }

    return ContentService.createTextOutput(JSON.stringify(responseObj))
      .setMimeType(ContentService.MimeType.JSON);
  } catch (err) {
    return ContentService.createTextOutput(JSON.stringify({ text: "❌ Error: " + err.toString() }))
      .setMimeType(ContentService.MimeType.JSON);
  }
}
