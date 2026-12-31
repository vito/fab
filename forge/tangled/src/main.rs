//! What forge/tangled.dang asks of Tangled, one command per question, around
//! Tangled's own SDK. Its CLI can't open a pull request from a fork.
//!
//! Arguments come in the environment, and texts in /in. Only the commands that
//! write log in, each for itself: `actor`, `open`, `edit`, `submit`, `close`
//! and `credentials`. The rest never read the password.
//!
//! A repository's records (tickets, which are issues and pull requests, and
//! patches, their versions) are on its knot, the server that has its Git
//! repository. The API indexes all knots and can lag behind them. Reads ask
//! the API. What decides whether to write again asks the knot.

mod credentials;

use std::time::Duration;

use anyhow::{Context as _, Result, anyhow, bail};
use serde_json::{Value, json};
use tangled::models::TicketState;
use tangled::write::{PendingAttestation, WritePolicy};
use tangled::xrpc::RecordWritten;
use tangled::{Did, ObjectId, RepoDid, Tangled};

const TICKET: &str = "org.tangled.track.ticket";
const PATCH: &str = "org.tangled.review.patch";
/// Ticket numbers looked for past the last one there is: a deleted ticket
/// leaves a gap.
const GAP: u64 = 5;

#[tokio::main]
async fn main() {
    let command = std::env::args().nth(1).unwrap_or_default();
    match run(&command).await {
        Ok(said) => println!("{said}"),
        Err(error) => {
            eprintln!("{error:#}");
            std::process::exit(1);
        }
    }
}

async fn run(command: &str) -> Result<String> {
    let host = Host::new()?;
    match command {
        "id" => Ok(host.repo(&var("REPO")?).await?.did.to_string()),
        "remote" => host.remote(&var("REPO")?).await,
        "fork" => host.fork(&var("REPO")?).await,
        "pull" => Ok(host.pull(&var("REPO")?, &var("NUM")?).await?.to_string()),
        "marked" => host.marked().await,
        "actor" => {
            let client = host.login().await?;
            let handle = client.current().user().await?.handle;
            let _ = client.logout().await;
            Ok(handle)
        }
        "open" => host.open().await,
        "edit" => host.edit().await,
        "submit" => host.submit().await,
        "close" => host.close().await,
        "credentials" => credentials::serve(host, var("REMOTE")?).await,
        _ => bail!("unknown command {command:?}"),
    }
}

fn var(name: &str) -> Result<String> {
    std::env::var(name).with_context(|| format!("{name} is not set"))
}

/// A fixture's address in place of the real one.
fn fixture(name: &str) -> Option<String> {
    std::env::var(name).ok().filter(|url| !url.is_empty())
}

fn text<'v>(value: &'v Value, pointer: &str) -> &'v str {
    value.pointer(pointer).and_then(Value::as_str).unwrap_or("")
}

struct Repo {
    did: RepoDid,
    owner: String,
    name: String,
    knot: String,
    default_branch: String,
}

pub struct Host {
    client: Tangled,
    http: reqwest::Client,
    knot: Option<String>,
}

impl Host {
    fn new() -> Result<Self> {
        let mut client = Tangled::builder().write_policy(WritePolicy::retrying(4));
        if let Some(api) = fixture("TANGLED_API") {
            client = client.appview(api)?;
        }
        let mut client = client.build();
        let knot = fixture("TANGLED_KNOT");
        if let Some(knot) = &knot {
            client = client.with_knot(knot)?;
        }
        let http = reqwest::Client::builder()
            .timeout(Duration::from_secs(60))
            .build()?;
        Ok(Self { client, http, knot })
    }

    // ------------------------------------------------------------- reading

    /// Null for a record that isn't there.
    async fn get(&self, base: &str, nsid: &str, query: &[(&str, &str)]) -> Result<Value> {
        let mut tries = 0;
        loop {
            tries += 1;
            let sent = self
                .http
                .get(format!("{base}/xrpc/{nsid}"))
                .query(query)
                .send()
                .await;
            let answer = match sent {
                Ok(answer) => answer,
                Err(_) if tries < 4 => {
                    tokio::time::sleep(Duration::from_millis(500 * tries)).await;
                    continue;
                }
                Err(error) => return Err(error).with_context(|| format!("{nsid} on {base}")),
            };
            let status = answer.status();
            if (status.is_server_error() || status.as_u16() == 429) && tries < 4 {
                tokio::time::sleep(Duration::from_millis(500 * tries)).await;
                continue;
            }
            let body: Value = answer
                .json()
                .await
                .with_context(|| format!("{nsid} on {base}: {status}"))?;
            if status.is_success() {
                return Ok(body);
            }
            let error = text(&body, "/error");
            if status.as_u16() == 404 || error == "RecordNotFound" || error == "NotFound" {
                return Ok(Value::Null);
            }
            bail!("{nsid} on {base}: {status} {error} {}", text(&body, "/message"));
        }
    }

    async fn api(&self, nsid: &str, query: &[(&str, &str)]) -> Result<Value> {
        self.get(self.client.appview(), nsid, query).await
    }

    fn knot_url(&self, repo: &Repo) -> String {
        self.knot
            .clone()
            .unwrap_or_else(|| format!("https://{}", repo.knot))
    }

    /// A record on the repository's knot, or null.
    async fn record(&self, repo: &Repo, collection: &str, rkey: &str) -> Result<Value> {
        let query = [
            ("repo", repo.did.as_str()),
            ("collection", collection),
            ("rkey", rkey),
        ];
        self.get(&self.knot_url(repo), "com.atproto.repo.getRecord", &query)
            .await
    }

    /// `name` is tangled.org/<handle>/<name>. The one fab has the DID of is
    /// that repository, whatever its owner's handle is by now.
    async fn repo(&self, name: &str) -> Result<Repo> {
        let pinned = fixture("TANGLED_ID").unwrap_or_default();
        if let Some((pinned_name, did)) = pinned.split_once(' ')
            && pinned_name.eq_ignore_ascii_case(name)
        {
            return self.repo_by_did(&did.parse()?).await;
        }
        let (owner, repo) = name
            .strip_prefix("tangled.org/")
            .and_then(|path| path.split_once('/'))
            .ok_or_else(|| anyhow!("{name} is not a repository on Tangled"))?;
        if owner.starts_with("did:") {
            bail!("{name} is not a repository on Tangled");
        }
        let did = self
            .client
            .resolve_repo(owner, repo)
            .await
            .with_context(|| format!("can't find {name} on Tangled"))?;
        self.repo_by_did(&did).await
    }

    async fn repo_by_did(&self, did: &RepoDid) -> Result<Repo> {
        let found = self
            .api("org.tangled.repo.getRepoByRepoDid", &[("repoDid", did.as_str())])
            .await?;
        let knot = text(&found, "/knot");
        if knot.is_empty() {
            bail!("Tangled has no public repository {did}");
        }
        Ok(Repo {
            did: did.clone(),
            owner: text(&found, "/value/declaration/owner").to_owned(),
            name: text(&found, "/value/declaration/name").to_owned(),
            knot: knot.to_owned(),
            default_branch: text(&found, "/defaultBranch").to_owned(),
        })
    }

    async fn name(&self, repo: &Repo) -> Result<String> {
        let owner = self
            .client
            .resolver()
            .lookup_user(&Did::new_owned(&repo.owner)?)
            .await?;
        Ok(format!("tangled.org/{}/{}", owner.handle, repo.name))
    }

    /// Where Git writes to it. The same URL on tangled.org redirects there,
    /// which a push doesn't follow; and the credential is for the knot alone.
    /// It has the name, not the DID, since the owner approves a push by it.
    async fn remote(&self, name: &str) -> Result<String> {
        let repo = self.repo(name).await?;
        let name = self.name(&repo).await?;
        Ok(name.replacen("tangled.org", &self.knot_url(&repo), 1))
    }

    /// The owner's fork of a repository, or that itself if it is theirs and
    /// they have no fork of it.
    async fn fork(&self, name: &str) -> Result<String> {
        let handle = var("TANGLED_HANDLE")?;
        let me = self.client.resolve_user(&handle).await?;
        let repo = self.repo(name).await?;
        let mut mine = Vec::new();
        let mut cursor = String::new();
        loop {
            let mut query = vec![("subject", repo.did.as_str()), ("limit", "1000")];
            if !cursor.is_empty() {
                query.push(("cursor", &cursor));
            }
            let page = self.api("org.tangled.repo.listForks", &query).await?;
            let forks = page["items"].as_array().cloned().unwrap_or_default();
            for fork in &forks {
                if text(fork, "/value/declaration/owner") == me.as_str() {
                    mine.push(format!(
                        "tangled.org/{handle}/{}",
                        text(fork, "/value/declaration/name")
                    ));
                }
            }
            cursor = text(&page, "/cursor").to_owned();
            if cursor.is_empty() || forks.is_empty() {
                break;
            }
        }
        match mine.as_slice() {
            [fork] => Ok(fork.clone()),
            [] if repo.owner == me.as_str() => Ok(name.to_owned()),
            [] => bail!("{handle} has no fork of {name}: make one at https://{name}/fork, then Retry"),
            forks => bail!("{handle} has more than one fork of {name} ({}), and fab can't tell which to use: keep one, then Retry", forks.join(", ")),
        }
    }

    /// As the API has it: the versions of a pull request, oldest first.
    async fn versions(&self, repo: &Repo, number: &str) -> Result<Vec<tangled::models::Patch>> {
        Ok(self
            .client
            .repo(&repo.did)
            .pulls()
            .versions()
            .of(number)
            .list()
            .send()
            .await?)
    }

    async fn ticket(&self, repo: &Repo, number: &str) -> Result<Value> {
        let uri = format!("at://{}/{TICKET}/{number}", repo.did);
        self.api("org.tangled.track.getTicketView", &[("uri", &uri)])
            .await
    }

    /// forge/host.dang's Pull.
    async fn pull(&self, name: &str, number: &str) -> Result<Value> {
        let repo = self.repo(name).await?;
        let (ticket, versions) = tokio::try_join!(
            self.ticket(&repo, number),
            self.versions(&repo, number)
        )?;
        let base = text(&ticket, "/targetBranch");
        let Some(shown) = versions.last().filter(|_| !base.is_empty()) else {
            bail!("{name} has no pull request {number}, or not yet");
        };
        let source = RepoDid::new(shown.head_repo()?);
        let head_repo = if source == repo.did {
            name.to_owned()
        } else {
            self.name(&self.repo_by_did(&source).await?).await?
        };
        Ok(json!({
            "repo": name,
            "headRepo": head_repo,
            "number": number.parse::<u64>()?,
            "url": format!("https://{name}/pulls/{number}"),
            "branch": shown.source_branch().unwrap_or(""),
            "head": shown.head()?.to_string(),
            "base": base,
            "baseOid": shown.base()?.to_string(),
            "onDefault": base == repo.default_branch,
            "draft": false,
            "author": text(&ticket, "/author/handle"),
            "title": text(&ticket, "/title/text"),
            "body": text(&ticket, "/body/text"),
            "state": match text(&ticket, "/state") {
                "open" => "OPEN",
                "closed" => "CLOSED",
                "completed" => "MERGED",
                other => bail!("{name}#{number} is {other:?}, a state fab doesn't know"),
            },
        }))
    }

    /// Our pull requests to a repository with this marker, the newest first:
    /// their number and record. The API finds them by author. It can lag, so
    /// the numbers after the last one it has are asked of the knot.
    async fn with_marker(&self, repo: &Repo, me: &str, marker: &str) -> Result<Vec<(u64, Value)>> {
        let mut newest = 0;
        let mut found = Vec::new();
        let search = async |author: &str, cursor: &str| {
            let mut query = vec![
                ("repo", repo.did.as_str()),
                ("nsid", TICKET),
                ("limit", if author.is_empty() { "20" } else { "100" }),
            ];
            for (key, value) in [("author", author), ("cursor", cursor)] {
                if !value.is_empty() {
                    query.push((key, value));
                }
            }
            self.api("org.tangled.search.query", &query).await
        };
        let number = |uri: &str| uri.rsplit('/').next().and_then(|key| key.parse::<u64>().ok());
        for hit in search("", "").await?["hits"].as_array().into_iter().flatten() {
            newest = newest.max(number(text(hit, "/uri")).unwrap_or(0));
        }
        let mut cursor = String::new();
        loop {
            let page = search(me, &cursor).await?;
            let hits = page["hits"].as_array().cloned().unwrap_or_default();
            for hit in &hits {
                if let Some(n) = number(text(hit, "/uri")) {
                    newest = newest.max(n);
                    // The index has when it was written, not always what it
                    // says now.
                    if text(hit, "/value/body/text").contains(marker) {
                        found.push(n);
                    }
                }
            }
            cursor = text(&page, "/cursor").to_owned();
            if cursor.is_empty() || hits.is_empty() {
                break;
            }
        }
        let mut next = newest + 1;
        while next <= newest + GAP {
            let record = self.record(repo, TICKET, &next.to_string()).await?;
            if !record.is_null() {
                newest = next;
                if text(&record, "/value/x-tngl-editor") == me {
                    found.push(next);
                }
            }
            next += 1;
        }
        found.sort_unstable();
        found.dedup();
        let mut marked = Vec::new();
        for n in found.into_iter().rev() {
            let record = self.record(repo, TICKET, &n.to_string()).await?;
            if text(&record, "/value/body/text").contains(marker)
                && !text(&record, "/value/targetBranch").is_empty()
            {
                marked.push((n, record));
            }
        }
        Ok(marked)
    }

    /// The commit a pull request shows, as its knot has it: "" if it has no
    /// version. A knot can't list the patches of one ticket.
    async fn shown(&self, repo: &Repo, number: &str) -> Result<(usize, String)> {
        let base = self.knot_url(repo);
        let mut versions = Vec::new();
        let mut cursor = String::new();
        loop {
            let mut query = vec![
                ("repo", repo.did.as_str()),
                ("collection", PATCH),
                ("limit", "100"),
            ];
            if !cursor.is_empty() {
                query.push(("cursor", &cursor));
            }
            let page = self
                .get(&base, "com.atproto.repo.listRecords", &query)
                .await?;
            let records = page["records"].as_array().cloned().unwrap_or_default();
            versions.extend(
                records
                    .iter()
                    .filter(|patch| text(patch, "/value/ticket") == number)
                    .map(|patch| {
                        (
                            text(patch, "/value/createdAt").to_owned(),
                            text(patch, "/value/head/oid").to_owned(),
                        )
                    }),
            );
            cursor = text(&page, "/cursor").to_owned();
            if cursor.is_empty() || records.is_empty() {
                break;
            }
        }
        versions.sort();
        let head = versions.last().map(|(_, head)| head.clone());
        Ok((versions.len(), head.unwrap_or_default()))
    }

    /// A ticket without a version is not a pull request yet: see `open`.
    async fn marked(&self) -> Result<String> {
        let repo = self.repo(&var("REPO")?).await?;
        let me = self.client.resolve_user(&var("TANGLED_HANDLE")?).await?;
        let from = self.repo(&var("HEAD_REPO")?).await?;
        let branch = var("BRANCH")?;
        for (number, _) in self.with_marker(&repo, me.as_str(), &var("MARKER")?).await? {
            let number = number.to_string();
            if let Some(shown) = self.versions(&repo, &number).await?.last()
                && shown.source_branch() == Some(&branch)
                && RepoDid::new(shown.head_repo()?) == from.did
            {
                return Ok(number);
            }
        }
        Ok(String::new())
    }

    // ------------------------------------------------------------- writing

    /// A session of our own, on the owner's account server.
    pub async fn login(&self) -> Result<Tangled> {
        let handle = var("TANGLED_HANDLE")?;
        let password = var("TANGLED_PASSWORD")?;
        let did = self
            .client
            .resolver()
            .resolve_user_fresh(&handle)
            .await
            .with_context(|| format!("looking up {handle}, the account connected in Settings"))?;
        let pds = match fixture("TANGLED_PDS") {
            Some(pds) => pds,
            None => {
                let pds = self.client.resolver().lookup_user_fresh(&did).await?.pds;
                if !pds.starts_with("https://") {
                    bail!("{handle}'s account server is {pds}, which is not HTTPS");
                }
                pds
            }
        };
        self.client
            .login(did.as_str(), password.trim())
            .pds(pds)
            .send()
            .await
            .map_err(|error| match error.status().map(|status| status.as_u16()) {
                // scriptOutput keeps 300 characters: what to do comes first.
                Some(400 | 401) => anyhow!(
                    "Tangled refused {handle}'s app password. Connect again in Settings, then Retry. ({error})"
                ),
                _ => anyhow!(error).context(format!("logging in to Tangled as {handle}")),
            })
    }

    /// Wait for the API to have a write, so that the caller reads it back.
    /// That it doesn't yet is not a failure of the write.
    async fn indexed<F>(&self, there: impl Fn() -> F)
    where
        F: Future<Output = Result<bool>>,
    {
        for _ in 0..60 {
            if there().await.unwrap_or(false) {
                return;
            }
            tokio::time::sleep(Duration::from_secs(1)).await;
        }
    }

    /// Says why, if that proves there is no pull request.
    ///
    /// Opening is two writes: the ticket, then its first version. If we stop
    /// between them, or can't tell what became of the second, the ticket is
    /// left, and asking again with the same marker goes on with it. Only a
    /// clear refusal takes the ticket back.
    async fn open(&self) -> Result<String> {
        match self.prepare().await {
            Ok(opening) => opening.write().await,
            // Nothing is written until everything it needs is there.
            Err(error) => Ok(format!("{error:#}")),
        }
    }

    async fn prepare(&self) -> Result<Opening<'_>> {
        let client = self.login().await?;
        let repo = self.repo(&var("REPO")?).await?;
        let from = self.repo(&var("HEAD_REPO")?).await?;
        let body = std::fs::read_to_string("/in/body")?;
        let marker = body
            .rfind("<!-- draft:")
            .and_then(|at| body[at..].find("-->").map(|end| &body[at..at + end + 3]))
            .ok_or_else(|| anyhow!("the description has no marker"))?;
        let me = client.current().did()?.to_string();
        let mut half = None;
        for (number, record) in self.with_marker(&repo, &me, marker).await? {
            let (versions, _) = self.shown(&repo, &number.to_string()).await?;
            if versions > 0 {
                half = Some((number.to_string(), record, true));
                break;
            }
            if text(&record, "/value/state") == "open" && half.is_none() {
                half = Some((number.to_string(), record, false));
            }
        }
        let head = var("SHA")?;
        let base = var("BASE")?;
        let merge_base = if matches!(half, Some((_, _, true))) {
            String::new()
        } else {
            self.merge_base(&repo, &from, &var("BASE_SHA")?, &head)
                .await?
        };
        Ok(Opening {
            host: self,
            client,
            repo,
            from,
            branch: var("BRANCH")?,
            title: var("TITLE")?,
            body,
            base,
            merge_base,
            head,
            half,
        })
    }

    async fn merge_base(&self, repo: &Repo, from: &Repo, base: &str, head: &str) -> Result<String> {
        let mut query = vec![("repos", from.did.as_str())];
        if from.did != repo.did {
            query.push(("repos", repo.did.as_str()));
        }
        query.extend([("base", base), ("head", head)]);
        let found = self.api("org.tangled.temp.git.getMergeBase", &query).await?;
        let commit = text(&found, "/commit");
        if commit.is_empty() {
            bail!("Tangled finds no commit that {head} and {base} share");
        }
        Ok(commit.to_owned())
    }

    async fn edit(&self) -> Result<String> {
        let client = self.login().await?;
        let repo = self.repo(&var("REPO")?).await?;
        let number = var("NUM")?;
        let new: Value = serde_json::from_slice(&std::fs::read("/in/edit")?)?;
        let (title, body) = (new["title"].as_str(), new["body"].as_str());
        let record = self.record(&repo, TICKET, &number).await?;
        change(&client, &repo, &number, &record, title, body).await?;
        let _ = client.logout().await;
        self.indexed(async || {
            let now = self.ticket(&repo, &number).await?;
            Ok(title.is_none_or(|title| text(&now, "/title/text") == title)
                && body.is_none_or(|body| text(&now, "/body/text") == body))
        })
        .await;
        Ok(String::new())
    }

    /// The version it has now is the lease: if someone else adds one first,
    /// this is refused.
    async fn submit(&self) -> Result<String> {
        let repo = self.repo(&var("REPO")?).await?;
        let number = var("NUM")?;
        let sha = var("SHA")?;
        let (count, shown) = self.shown(&repo, &number).await?;
        if shown != sha {
            if count == 0 {
                bail!("{number} is not a pull request: it has no version");
            }
            // The SDK counts them by the API.
            self.indexed(async || Ok(self.versions(&repo, &number).await?.len() >= count))
                .await;
            let client = self.login().await?;
            let submitted = client
                .repo(&repo.did)
                .pulls()
                .resubmit(&number)
                .head(ObjectId::from_hex(sha.as_bytes())?)
                .after(count - 1)
                .send()
                .await;
            done(submitted)?;
            let _ = client.logout().await;
        }
        self.indexed(async || {
            let versions = self.versions(&repo, &number).await?;
            Ok(versions.last().is_some_and(|last| last.record.head.oid.as_str() == sha))
        })
        .await;
        Ok(String::new())
    }

    async fn close(&self) -> Result<String> {
        let client = self.login().await?;
        let repo = self.repo(&var("REPO")?).await?;
        let number = var("NUM")?;
        done(client.repo(&repo.did).pulls().close(&number).send().await)?;
        let _ = client.logout().await;
        self.indexed(async || Ok(text(&self.ticket(&repo, &number).await?, "/state") != "open"))
            .await;
        Ok(String::new())
    }
}

/// Give a ticket these texts. A knot refuses to be told what it has already.
async fn change(
    client: &Tangled,
    repo: &Repo,
    number: &str,
    record: &Value,
    title: Option<&str>,
    body: Option<&str>,
) -> Result<()> {
    let title = title.filter(|new| text(record, "/value/title/text") != *new);
    let body = body.filter(|new| text(record, "/value/body/text") != *new);
    if title.is_none() && body.is_none() {
        return Ok(());
    }
    let changed = client
        .repo(&repo.did)
        .pulls()
        .update(number)
        .maybe_title(title)
        .maybe_body(body)
        .send()
        .await;
    done(changed)
}

/// A write that changes nothing isn't sent, which is as good.
fn done<T>(written: tangled::Result<T>) -> Result<()> {
    match written {
        Ok(_) | Err(tangled::Error::Unchanged { .. }) => Ok(()),
        Err(error) => Err(error.into()),
    }
}

/// Whether a server said no to a write, so that it didn't happen.
fn refused(error: &tangled::Error) -> bool {
    match error {
        tangled::Error::Xrpc { status, .. } => status.is_client_error(),
        tangled::Error::Auth { .. } | tangled::Error::RolledBack { .. } => true,
        tangled::Error::Transport { sent, .. } => !sent,
        _ => false,
    }
}

struct Opening<'h> {
    host: &'h Host,
    client: Tangled,
    repo: Repo,
    from: Repo,
    branch: String,
    title: String,
    body: String,
    base: String,
    merge_base: String,
    head: String,
    /// The ticket an earlier try left, and whether it is a pull request.
    half: Option<(String, Value, bool)>,
}

impl Opening<'_> {
    async fn write(&self) -> Result<String> {
        let pulls = self.client.repo(&self.repo.did).pulls();
        let number = match &self.half {
            Some((_, _, true)) => return Ok(String::new()),
            Some((number, record, false)) => {
                self.attest(record).await?;
                let (title, body) = (Some(&*self.title), Some(&*self.body));
                change(&self.client, &self.repo, number, record, title, body).await?;
                number.clone()
            }
            None => match self.ticket().await {
                Ok(number) => number,
                Err(error) if refused(&error) => return Ok(error.to_string()),
                Err(error) => return Err(error.into()),
            },
        };
        // For the checks: stop where a crash would hurt most.
        if fixture("TANGLED_STOP_HALFWAY").is_some() {
            std::process::abort();
        }
        // The new ticket is asked of the knot, and has no version to
        // follow, so this is its first.
        let submitted = pulls
            .resubmit(&number)
            .base(ObjectId::from_hex(self.merge_base.as_bytes())?)
            .head(ObjectId::from_hex(self.head.as_bytes())?)
            .source_repo(self.from.did.as_did().clone())
            .source_branch(&self.branch)
            .send()
            .await;
        if let Err(error) = submitted {
            if !refused(&error) {
                return Err(error.into());
            }
            // Only the repository's own people can delete it.
            if pulls.delete(&number).send().await.is_err() {
                done(pulls.close(&number).send().await)
                    .with_context(|| format!("{error}, and its ticket {number} is still open"))?;
            }
            return Ok(error.to_string());
        }
        let _ = self.client.logout().await;
        self.host
            .indexed(async || Ok(!self.host.versions(&self.repo, &number).await?.is_empty()))
            .await;
        Ok(String::new())
    }

    async fn ticket(&self) -> tangled::Result<String> {
        let record = json!({
            "$type": TICKET,
            "title": {"$type": "org.tangled.markup.markdown#inline", "text": self.title},
            "body": {"$type": "org.tangled.markup.markdown", "text": self.body},
            "state": TicketState::Open.as_str(),
            "targetBranch": self.base,
            "createdAt": jiff::Timestamp::now().to_string(),
        });
        let written = self
            .client
            .writer(&self.repo.knot)?
            .create(&self.repo.did, TICKET, record)
            .await?;
        Ok(written.rkey())
    }

    /// Our account's word that a record is ours, which we may have stopped
    /// before giving. Giving it again does no harm.
    async fn attest(&self, record: &Value) -> Result<()> {
        let written: RecordWritten = serde_json::from_value(json!({
            "uri": record["uri"],
            "cid": record["cid"],
        }))?;
        self.client
            .writer(&self.repo.knot)?
            .attest(&PendingAttestation::of(&written))
            .await?;
        Ok(())
    }
}
