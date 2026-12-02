//! Opt-in transport for future normal posts. Legacy question state is never opened.
use crate::{
    ask_gate,
    commands::AskArgs,
    core::{Effects, Result},
};
use chrono::{DateTime, NaiveDateTime, TimeDelta, TimeZone, Utc};
use regex::Regex;
use serde::Deserialize;
use serde_json::{json, Value};
use sha2::{Digest, Sha256};
use std::{
    fs,
    io::{Read, Write},
    path::{Path, PathBuf},
    sync::LazyLock,
};

const DOMAIN: &str = "discord-conversation-mode-v1";
const RUNNER: &str = "D:/CC/Tools/discord-ask/unattended-runner.exe";
const INPUT_LIMIT: u64 = 1 << 20;
const IMAGE_LIMIT: u64 = 10 * 1024 * 1024;
const IMAGE_TOTAL_LIMIT: u64 = 23 * 1024 * 1024;
const INVALID_MODE: &str = "新しい質問・報告の設定が不正です。設定を有効として扱いません";
const INVALID_INPUT: &str = "新しい投稿の入力を読み取れないか、内容が不正です";
const INVALID_RUNNER: &str = "新しい質問・報告のRunner設定を確認できません";
const SAVE_FAILED: &str = "新しい投稿の入力を保存できません";
const CHILD_FAILED: &str = "新しい質問・報告の処理が完了していません。同じ内容で再実行してください";
const CLARIFICATION_FAILED: &str = "説明の送信を確認できませんでした。元の本文と要求を保持し、本人の現在の返信と配達記録を確認してください";
const DECISION_REQUIRED: &str =
    "新しい質問には --decision-file で元ToDoと判断範囲を指定してください";
const ORIGIN_REQUIRED: &str = "元スレッドの数値IDを --thread または判断範囲の origin_thread_id に指定し、両方の指定を一致させてください";

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Mode {
    domain: String,
    enabled: bool,
}

pub fn enabled(home: &Path) -> Result<bool> {
    let path = home.join("conversation-mode.json");
    match fs::symlink_metadata(&path) {
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(false),
        Ok(info) if info.is_file() => {}
        _ => return Err(INVALID_MODE.into()),
    }
    let bytes = read_bounded(&path, 4096).map_err(|_| INVALID_MODE)?;
    let mode: Mode = serde_json::from_slice(&bytes).map_err(|_| INVALID_MODE)?;
    if mode.domain != DOMAIN || (mode.enabled && !home.is_absolute()) {
        return Err(INVALID_MODE.into());
    }
    Ok(mode.enabled)
}

fn read_bounded(path: &Path, limit: u64) -> Result<Vec<u8>> {
    let file = crate::project::open_regular_source(path).map_err(|_| INVALID_INPUT)?;
    let info = file.metadata().map_err(|_| INVALID_INPUT)?;
    if !info.is_file() || info.len() > limit {
        return Err(INVALID_INPUT.into());
    }
    let mut bytes = Vec::new();
    file.take(limit + 1)
        .read_to_end(&mut bytes)
        .map_err(|_| INVALID_INPUT)?;
    if bytes.len() as u64 > limit {
        return Err(INVALID_INPUT.into());
    }
    Ok(bytes)
}

fn body(path: &Path) -> Result<String> {
    let text = String::from_utf8(read_bounded(path, INPUT_LIMIT)?).map_err(|_| INVALID_INPUT)?;
    Ok(text.replace("\r\n", "\n").replace('\r', "\n"))
}

fn sha(bytes: &[u8]) -> String {
    format!("{:x}", Sha256::digest(bytes))
}

pub(crate) fn canonical(value: &Value) -> Value {
    match value {
        Value::Object(values) => {
            let sorted: std::collections::BTreeMap<_, _> = values.iter().collect();
            Value::Object(
                sorted
                    .into_iter()
                    .map(|(key, value)| (key.clone(), canonical(value)))
                    .collect(),
            )
        }
        Value::Array(values) => Value::Array(values.iter().map(canonical).collect()),
        _ => value.clone(),
    }
}

fn numeric_id(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= 20
        && value.bytes().all(|byte| byte.is_ascii_digit())
        && value.parse::<u64>().is_ok_and(|id| id != 0)
}

fn origin(args: &AskArgs, decision: &Value) -> Result<String> {
    let mut found: Option<&str> = None;
    for value in [
        decision.get("origin_thread_id"),
        decision
            .get("scope")
            .and_then(|scope| scope.get("origin_thread_id")),
    ]
    .into_iter()
    .flatten()
    {
        let id = value
            .as_str()
            .filter(|id| numeric_id(id))
            .ok_or(ORIGIN_REQUIRED)?;
        if found.is_some_and(|prior| prior != id) {
            return Err(ORIGIN_REQUIRED.into());
        }
        found = Some(id);
    }
    if let Some(id) = args.thread.as_deref() {
        if !numeric_id(id) || found.is_some_and(|prior| prior != id) {
            return Err(ORIGIN_REQUIRED.into());
        }
        found = Some(id);
    }
    found
        .map(str::to_owned)
        .ok_or_else(|| ORIGIN_REQUIRED.into())
}

struct Attachment {
    file: tempfile::NamedTempFile,
    hash: String,
    size: u64,
    extension: String,
    source: PathBuf,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct MediaSource {
    domain: String,
    source_path: PathBuf,
    snapshot_path: PathBuf,
    sha256: String,
    size: u64,
}

fn image_source(path: &Path) -> Result<PathBuf> {
    let absolute = std::path::absolute(path).map_err(|_| INVALID_INPUT)?;
    for parent in absolute.ancestors() {
        let key = parent
            .file_name()
            .unwrap_or_default()
            .to_string_lossy()
            .to_lowercase();
        if key.starts_with(".env")
            || key.contains("password")
            || key.contains("secret")
            || key.contains("token")
            || matches!(
                key.as_str(),
                ".ssh" | ".aws" | ".azure" | ".gnupg" | "credentials" | "id_rsa" | "id_ed25519"
            )
        {
            return Err(INVALID_INPUT.into());
        }
        let info = fs::symlink_metadata(parent).map_err(|_| INVALID_INPUT)?;
        if info.file_type().is_symlink() {
            return Err(INVALID_INPUT.into());
        }
        #[cfg(windows)]
        {
            use std::os::windows::fs::MetadataExt;
            if info.file_attributes() & 0x400 != 0 {
                return Err(INVALID_INPUT.into());
            }
        }
    }
    fs::canonicalize(&absolute).map_err(|_| INVALID_INPUT.into())
}

fn private_directory(path: &Path) -> Result<()> {
    let mut builder = fs::DirBuilder::new();
    builder.recursive(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::DirBuilderExt;
        builder.mode(0o700);
    }
    builder.create(path).map_err(|_| SAVE_FAILED.into())
}

fn attachments(
    root: &Path,
    effects: &mut dyn Effects,
    paths: &[PathBuf],
    question: Option<&crate::question_images::Scope>,
    allow_video: bool,
) -> Result<Vec<Attachment>> {
    if paths.len() > 10 {
        return Err("新しい投稿に添付できる画像は10件までです".into());
    }
    let mut inputs = Vec::new();
    let mut total = 0u64;
    for path in paths {
        let extension = path
            .extension()
            .and_then(|ext| ext.to_str())
            .unwrap_or("")
            .to_ascii_lowercase();
        if !matches!(
            extension.as_str(),
            "png" | "jpg" | "jpeg" | "webp" | "gif" | "bmp" | "tif" | "tiff" | "mp4"
        ) {
            return Err("新しい投稿は画像またはMP4動画の添付に対応しています".into());
        }
        if extension == "mp4" && !allow_video {
            return Err("MP4動画は判断範囲を指定した通常の質問へ添付してください".into());
        }
        // Retain the original spelling's namespace before resolving it. The
        // same lease stays alive through qualification and byte snapshotting.
        let source_lease = crate::project::pin_plain_source(path)?;
        let source = image_source(path)?;
        let info = fs::metadata(&source).map_err(|_| INVALID_INPUT)?;
        total = total.checked_add(info.len()).ok_or(INVALID_INPUT)?;
        let limit = if extension == "mp4" {
            crate::conversation_video::LIMIT as u64
        } else {
            IMAGE_LIMIT
        };
        if !info.is_file() || info.len() > limit || total > IMAGE_TOTAL_LIMIT {
            return Err(INVALID_INPUT.into());
        }
        inputs.push((source, extension, info.len(), limit, source_lease));
    }
    let mut result = Vec::new();
    for (source, extension, expected_size, limit, _image_source) in inputs {
        // Fresh Go verification rechecks this original scope and the immutable
        // source receipt. A generic snapshot name never grants image authority.
        let guard = effects
            .run(
                &[
                    "D:/CC/Tools/client-records/scrub391.exe".into(),
                    "--guard-path".into(),
                    string_path(&source)?,
                ],
                10,
            )
            .map_err(|_| "添付元の保護範囲を確認できません。画像は送信していません")?;
        let proof: Value = serde_json::from_str(&guard.stdout)
            .map_err(|_| "添付元の保護範囲を確認できません。画像は送信していません")?;
        let qualified = if guard.code == 0
            && proof["client_resource"] == true
            && (proof["classification_unverified"] == true
                || (proof["classification_policy"] == "owner-client-rule-20261027"
                    && proof["classification_basis"] == "owner_rule_unattributed_location"
                    && proof["access_allowed"] == false
                    && proof["protection_status"] == "protected"
                    && proof["classification_unverified"] == false
                    && proof["protection_categories"] == json!(["client_project"])))
        {
            if extension == "mp4" {
                return Err("動画の元ファイルの資格を確認できません。送信していません".into());
            }
            Some(crate::question_images::preflight(
                effects,
                &source,
                question.ok_or("添付元の保護範囲を確認できません。画像は送信していません")?,
            )?)
        } else if guard.code == 0
            && proof["client_resource"] == false
            && proof["classification_unverified"] == false
        {
            None
        } else {
            return Err("添付元の保護範囲を確認できません。画像は送信していません".into());
        };
        let input = crate::project::open_regular_source(&source).map_err(|_| INVALID_INPUT)?;
        let info = input.metadata().map_err(|_| INVALID_INPUT)?;
        if !info.is_file() || info.len() != expected_size || info.len() > limit {
            return Err(INVALID_INPUT.into());
        }
        let mut input = input.take(info.len().checked_add(1).ok_or(INVALID_INPUT)?);
        let mut snapshot = tempfile::NamedTempFile::new_in(root).map_err(|_| SAVE_FAILED)?;
        let mut digest = Sha256::new();
        let mut size = 0u64;
        let mut buffer = [0u8; 65536];
        loop {
            let count = input.read(&mut buffer).map_err(|_| INVALID_INPUT)?;
            if count == 0 {
                break;
            }
            size += count as u64;
            if size > info.len() {
                return Err(INVALID_INPUT.into());
            }
            digest.update(&buffer[..count]);
            snapshot
                .write_all(&buffer[..count])
                .map_err(|_| SAVE_FAILED)?;
        }
        if size != info.len() {
            return Err(INVALID_INPUT.into());
        }
        if extension == "mp4" {
            use std::io::{Seek, SeekFrom};
            snapshot
                .as_file_mut()
                .seek(SeekFrom::Start(0))
                .map_err(|_| SAVE_FAILED)?;
            let mut video = vec![0; size as usize];
            let read = snapshot.as_file_mut().read_exact(&mut video);
            let mut extra = [0];
            let ended = snapshot.as_file_mut().read(&mut extra);
            let checked = if read.is_err() || !matches!(ended, Ok(0)) {
                Err(INVALID_INPUT.into())
            } else {
                crate::conversation_video::validate(&video)
            };
            video.fill(0);
            extra.fill(0);
            checked?;
        }
        let hash = format!("{:x}", digest.finalize());
        if qualified.is_some_and(|proof| proof.sha256 != hash || proof.size != size) {
            return Err(INVALID_INPUT.into());
        }
        snapshot.as_file().sync_all().map_err(|_| SAVE_FAILED)?;
        result.push(Attachment {
            file: snapshot,
            hash,
            size,
            extension,
            source,
        });
    }
    Ok(result)
}

fn save_media_source(
    root: &Path,
    path: &Path,
    source: &Path,
    snapshot: &Path,
    hash: &str,
    size: u64,
) -> Result<()> {
    match fs::symlink_metadata(path) {
        Ok(info) => {
            if !info.is_file() || info.file_type().is_symlink() {
                return Err(SAVE_FAILED.into());
            }
            let receipt: MediaSource =
                serde_json::from_slice(&read_bounded(path, 64 * 1024)?).map_err(|_| SAVE_FAILED)?;
            if receipt.domain != "discord-conversation-media-source-v1"
                || receipt.snapshot_path != snapshot
                || receipt.sha256 != hash
                || receipt.size != size
                || !receipt.source_path.is_absolute()
            {
                return Err(SAVE_FAILED.into());
            }
            // Same-byte retries retain the first source, which Go must verify
            // again. Renaming an input must never overwrite that provenance.
            return Ok(());
        }
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
        Err(_) => return Err(SAVE_FAILED.into()),
    }
    let receipt = json!({"domain":"discord-conversation-media-source-v1", "source_path":string_path(source)?, "snapshot_path":string_path(snapshot)?, "sha256":hash, "size":size});
    save_bytes(root, path, receipt.to_string().as_bytes())
}

fn install(file: tempfile::NamedTempFile, path: &Path, expected: &str, size: u64) -> Result<()> {
    // tempfile's Windows publication uses native paths. Canonicalizing the
    // existing parent retains this exact destination and its long-path form.
    #[cfg(windows)]
    let native_path = fs::canonicalize(path.parent().ok_or(SAVE_FAILED)?)
        .map_err(|_| SAVE_FAILED)?
        .join(path.file_name().ok_or(SAVE_FAILED)?);
    #[cfg(windows)]
    let path = native_path.as_path();
    match file.persist_noclobber(path) {
        Ok(_) => Ok(()),
        Err(error) if error.error.kind() == std::io::ErrorKind::AlreadyExists => {
            let info = fs::symlink_metadata(path).map_err(|_| SAVE_FAILED)?;
            if !info.is_file() || info.len() != size {
                return Err(SAVE_FAILED.into());
            }
            let mut input = crate::project::open_regular_source(path)
                .map_err(|_| SAVE_FAILED)?
                .take(size.checked_add(1).ok_or(SAVE_FAILED)?);
            let mut digest = Sha256::new();
            let mut count = 0u64;
            let mut buffer = [0u8; 65536];
            loop {
                let n = input.read(&mut buffer).map_err(|_| SAVE_FAILED)?;
                if n == 0 {
                    break;
                }
                count += n as u64;
                digest.update(&buffer[..n]);
            }
            if count != size || format!("{:x}", digest.finalize()) != expected {
                return Err(SAVE_FAILED.into());
            }
            Ok(())
        }
        Err(_) => Err(SAVE_FAILED.into()),
    }
}

fn save_bytes(root: &Path, path: &Path, bytes: &[u8]) -> Result<()> {
    let mut file = tempfile::NamedTempFile::new_in(root).map_err(|_| SAVE_FAILED)?;
    file.write_all(bytes).map_err(|_| SAVE_FAILED)?;
    file.as_file().sync_all().map_err(|_| SAVE_FAILED)?;
    install(file, path, &sha(bytes), bytes.len() as u64)
}

struct RunnerStorage {
    config: PathBuf,
    home: PathBuf,
    _lease: crate::project::QuestionSourceLease,
}

// Match the Go Runner's time.Parse(time.RFC3339) inputs, including the
// one-digit hour, comma fractions and extended numeric offsets it accepts.
fn runner_since(value: &str) -> Option<DateTime<Utc>> {
    static SINCE: LazyLock<Regex> = LazyLock::new(|| {
        Regex::new(concat!(
            r"\A(?P<local>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{1,2}:[0-9]{2}:[0-5][0-9])",
            r"(?:[.,](?P<fraction>[0-9]+))?(?:Z|(?P<sign>[+-])(?P<hours>[0-9]{2}):(?P<minutes>[0-9]{2}))\z",
        ))
        .expect("Runner timestamp pattern is valid")
    });
    let fields = SINCE.captures(value)?;
    let local = &fields["local"];
    let local = match fields.name("fraction") {
        Some(fraction) => format!("{local}.{}", fraction.as_str()),
        None => local.to_owned(),
    };
    let local = NaiveDateTime::parse_from_str(&local, "%Y-%m-%dT%H:%M:%S%.f")
        .ok()?
        .and_utc();
    let Some(sign) = fields.name("sign") else {
        return Some(local);
    };
    let hours = fields["hours"].parse::<i64>().ok()?;
    let minutes = fields["minutes"].parse::<i64>().ok()?;
    if hours > 24 || minutes > 60 {
        return None;
    }
    let offset = (60 * hours + minutes) * if sign.as_str() == "-" { -1 } else { 1 };
    Some(local - TimeDelta::minutes(offset))
}

fn runner_storage(ask_home: &Path) -> Result<RunnerStorage> {
    let config = ask_home.join("unattended/config.json");
    // Keep the same Windows config in place until the Runner reads it.
    let lease = crate::project::pin_plain_source(&config).map_err(|_| INVALID_RUNNER)?;
    let properties: serde_json::Map<String, Value> =
        serde_json::from_slice(&read_bounded(&config, INPUT_LIMIT)?).map_err(|_| INVALID_RUNNER)?;
    let field = |key: &str| {
        let mut values = properties
            .iter()
            .filter(|(name, _)| name.eq_ignore_ascii_case(key));
        let value = values.next().and_then(|(_, value)| value.as_str());
        if values.next().is_some() {
            return Err(INVALID_RUNNER);
        }
        value.ok_or(INVALID_RUNNER)
    };
    let home = PathBuf::from(field("home")?);
    let since = runner_since(field("since")?).ok_or(INVALID_RUNNER)?;
    // Same scope and cutoff as unattended-runner/loadConversationRunner.
    let cutoff = Utc.with_ymd_and_hms(2026, 10, 13, 0, 0, 0).unwrap();
    if !home.is_absolute()
        || field("project")? != "cc-pc-tools-rs"
        || since < cutoff
        || since > Utc::now()
    {
        return Err(INVALID_RUNNER.into());
    }
    Ok(RunnerStorage {
        config,
        home,
        _lease: lease,
    })
}

fn runner_args(config: &Path, command: &str) -> Result<Vec<String>> {
    Ok(vec![
        RUNNER.into(),
        "conversation".into(),
        "--config".into(),
        config.to_str().ok_or(INVALID_INPUT)?.into(),
        command.into(),
    ])
}

fn string_path(path: &Path) -> Result<String> {
    path.to_str()
        .map(str::to_owned)
        .ok_or_else(|| INVALID_INPUT.into())
}

// Only receipt metadata is public. In particular, private snapshot/attachment
// paths, title, raw child diagnostics, question/answer bodies and intents stay private.
fn metadata(raw: &str, ask: bool, check_only: bool) -> Result<Value> {
    if raw.len() > INPUT_LIMIT as usize {
        return Err(CHILD_FAILED.into());
    }
    let result: Value = serde_json::from_str(raw).map_err(|_| CHILD_FAILED)?;
    let values = result.as_object().ok_or(CHILD_FAILED)?;
    let request = values
        .get("request_id")
        .and_then(Value::as_str)
        .ok_or(CHILD_FAILED)?;
    if request.is_empty()
        || request.len() > 80
        || !request
            .bytes()
            .all(|c| c.is_ascii_alphanumeric() || c == b'-' || c == b'_')
    {
        return Err(CHILD_FAILED.into());
    }
    if ask {
        if result["phase"] == "duplicate"
            && (result["outcome"] != "existing_question_images_differ"
                || result["wait_requested"] != false
                || result.get("url").is_some_and(|url| !url.is_string()))
        {
            return Err(CHILD_FAILED.into());
        }
        if !matches!(
            result["phase"].as_str(),
            Some("posted" | "waiting" | "answered" | "applied" | "closed" | "duplicate")
        ) {
            return Err(CHILD_FAILED.into());
        }
    } else if result["domain"] != "discord-conversation-v1"
        || if check_only {
            result["delivery"] != "not_sent" || result["check_only"] != true
        } else {
            result["delivery"] != "verified"
        }
    {
        return Err(CHILD_FAILED.into());
    }
    let mut public = serde_json::Map::new();
    for (key, value) in values {
        let valid = match key.as_str() {
            "request_id" | "sender_request_id" => value.as_str().is_some_and(|v| {
                !v.is_empty()
                    && v.len() <= 80
                    && v.bytes()
                        .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
            }),
            "todo_id" | "actor_todo_id" => value.as_u64().is_some_and(|id| id != 0),
            "origin_thread_id"
            | "thread_id"
            | "message_id"
            | "question_message_id"
            | "progress_thread_id" => value.as_str().is_some_and(numeric_id),
            "input_sha256"
            | "question_fingerprint"
            | "decision_identity_sha256"
            | "question_body_sha256"
            | "body_sha256"
            | "source_body_sha256"
            | "binding_sha256"
            | "question_receipt_sha256" => value
                .as_str()
                .is_some_and(|v| v.len() == 64 && v.bytes().all(|b| b.is_ascii_hexdigit())),
            "created_at" => value
                .as_str()
                .is_some_and(|v| chrono::DateTime::parse_from_rfc3339(v).is_ok()),
            "wait_requested" | "wait_deferred" | "reused" => value.is_boolean(),
            "check_only" | "original_intent_retained" => check_only && value == true,
            "phase" => matches!(
                value.as_str(),
                Some("posted" | "waiting" | "answered" | "applied" | "closed" | "duplicate")
            ),
            "delivery" => value == "verified" || (check_only && value == "not_sent"),
            "outcome" => value == "existing_question_images_differ",
            "domain" => value == "discord-conversation-v1",
            "url" => value.as_str().is_some_and(|url| {
                url.strip_prefix("https://discord.com/channels/")
                    .is_some_and(|path| {
                        let parts: Vec<_> = path.split('/').collect();
                        parts.len() == 2 && parts.iter().all(|part| numeric_id(part))
                    })
            }),
            _ => continue,
        };
        if !valid {
            return Err(CHILD_FAILED.into());
        }
        public.insert(key.clone(), value.clone());
    }
    Ok(Value::Object(public))
}

fn execute(
    effects: &mut dyn Effects,
    args: &[String],
    ask: bool,
    check_only: bool,
) -> Result<Option<Value>> {
    let deadline = std::time::Instant::now() + std::time::Duration::from_secs(90);
    loop {
        let remaining = deadline.saturating_duration_since(std::time::Instant::now());
        if remaining.as_secs() == 0 {
            return Err(CHILD_FAILED.into());
        }
        let output = effects
            .run(args, remaining.as_secs().min(65))
            .map_err(|_| CHILD_FAILED)?;
        // Only a proven pre-operation lease collision is retried automatically.
        // The exact immutable request/arguments are retained on every attempt.
        if output.code == 2 && output.stdout.trim() == "busy" {
            std::thread::sleep(std::time::Duration::from_millis(250));
            continue;
        }
        if output.code != 0 {
            let stage = output
                .stdout
                .trim()
                .strip_prefix("conversation unavailable: ");
            if let Some(
                stage @ ("actor_scope"
                | "task_scope"
                | "original_task"
                | "input_mismatch"
                | "sender_origin_scope"
                | "sender_source_scope"
                | "sender_image_qualification"
                | "sender_busy"
                | "sender_network"
                | "sender_rate_limited"
                | "sender_deadline"
                | "send_pending"
                | "verification_pending"
                | "wait_pending"
                | "deadline"
                | "operation_pending"),
            ) = stage
            {
                return Err(format!("{CHILD_FAILED} [conversation:{stage}]"));
            }
            return Err(CHILD_FAILED.into());
        }
        return Ok(Some(metadata(&output.stdout, ask, check_only)?));
    }
}

pub fn try_ask(home: &Path, effects: &mut dyn Effects, args: &AskArgs) -> Result<Option<Value>> {
    if args.dry_run || !enabled(home)? {
        return Ok(None);
    }
    let actor = match (args.scheduler_item, args.scheduler_job.as_deref()) {
        (None, None) => None,
        (Some(item), Some(job)) if item > 0 && crate::core::valid_job(job) => Some((item, job)),
        _ => return Err(INVALID_INPUT.into()),
    };
    let text = body(&args.body_file)?;
    let validate_body = |body: &str| {
        ask_gate::enforce(&args.title, body, args.owner_only)?;
        crate::recovery_messages::validate_question_body(body)
    };
    validate_body(&text)?;
    crate::recovery_messages::validate_question_title(&args.title)?;
    let decision_path = args.decision_file.as_ref().ok_or(DECISION_REQUIRED)?;
    let decision: Value =
        serde_json::from_slice(&read_bounded(decision_path, INPUT_LIMIT)?).map_err(|_| INVALID_INPUT)?;
    let todo = decision
        .get("todo_id")
        .and_then(Value::as_u64)
        .filter(|id| *id != 0)
        .ok_or(DECISION_REQUIRED)?;
    let origin = origin(args, &decision)?;
    let delegated = actor.is_some_and(|(item, _)| item != todo);
    crate::decision_identity::validate_syntax(&decision)?;
    let decision_bytes = canonical(&decision).to_string();
    if decision_bytes.len() as u64 > crate::outbound_format::BODY_LIMIT {
        return Err(INVALID_INPUT.into());
    }
    crate::recovery_messages::validate_followup_text(&decision_bytes)?;
    let runner = runner_storage(home)?;
    let mut argv = runner_args(&runner.config, "ask")?;
    let root = home.join("conversation-bridge");
    private_directory(&root)?;
    let scope = crate::question_images::Scope::from_decision(todo, &text, &decision);
    let snapshots = attachments(&root, effects, &args.attach, scope.as_ref(), true)?;
    let decision = decision_bytes;
    let mut identity = json!([
        "normal-ask-v1",
        sha(text.as_bytes()),
        sha(decision.as_bytes()),
        todo,
        args.title,
        origin
    ]);
    if !snapshots.is_empty() {
        identity
            .as_array_mut()
            .ok_or(INVALID_INPUT)?
            .push(json!(snapshots
                .iter()
                .map(|file| json!([file.hash, file.extension]))
                .collect::<Vec<_>>()));
    }
    let original_request = format!("normal-ask-{}", sha(identity.to_string().as_bytes()));
    // Attachment qualification binds the original body and decision digests.
    // A delegated retry can reuse an existing choice. For a first ask,
    // only the original ToDo's worker can pin the bridge's formatted body.
    let text = if snapshots.is_empty() && crate::outbound_format::is_prose(&text) {
        let original_directory = root.join(&original_request);
        let runner_body = runner
            .home
            .join("conversations")
            .join(&original_request)
            .join("question.txt");
        if delegated {
            // The Runner validates live actor ownership. A tentative caller
            // can reuse an existing choice but cannot make that choice here.
            let saved = if saved_original(&runner_body, &text)? {
                None
            } else {
                formatted_body(&original_directory)?
            };
            match saved {
                Some(saved) => {
                    validate_body(&saved)?;
                    crate::outbound_format::validate(&text, &saved)?;
                    saved
                }
                None => text,
            }
        } else {
            freeze_body(
                &root,
                &original_directory,
                &runner_body,
                &text,
                || effects.format_outbound_body(&text),
                validate_body,
            )?
        }
    } else {
        text
    };
    identity[1] = json!(sha(text.as_bytes()));
    let request = format!("normal-ask-{}", sha(identity.to_string().as_bytes()));
    let retained_directory = root.join(&request);
    // When there is no attachment or previous snapshot to keep, pass an
    // isolated copy to Go. Only Go saves inputs after checking the actor.
    let tentative = if delegated
        && snapshots.is_empty()
        && !saved_original(&retained_directory.join("body.txt"), &text)?
    {
        Some(tempfile::tempdir_in(&root).map_err(|_| SAVE_FAILED)?)
    } else {
        None
    };
    let directory = tentative
        .as_ref()
        .map_or(retained_directory.as_path(), |dir| dir.path());
    private_directory(directory)?;
    let body_path = directory.join("body.txt");
    let decision_path = directory.join("decision.json");
    save_bytes(&root, &body_path, text.as_bytes())?;
    save_bytes(&root, &decision_path, decision.as_bytes())?;
    argv.extend([
        "--request-id".into(),
        request,
        "--todo-id".into(),
        todo.to_string(),
        "--origin-thread".into(),
        origin,
        "--body-file".into(),
        string_path(&body_path)?,
        "--decision-file".into(),
        string_path(&decision_path)?,
        "--title".into(),
        args.title.clone(),
        "--wait".into(),
    ]);
    // Actor context is routing evidence, never part of the original question ID.
    if let Some((item, job)) = actor {
        argv.extend([
            "--scheduler-item".into(),
            item.to_string(),
            "--scheduler-job".into(),
            job.into(),
        ]);
    }
    append_attachments(&root, directory, snapshots, &mut argv)?;
    execute(effects, &argv, true, false)
}

/// The normal CLI uses this entry before either transport consumes its inputs.
/// Existing request identity and body bytes are never rewritten by privacy checks.
pub fn try_qualified_ask(
    home: &Path,
    effects: &mut dyn Effects,
    registry: &Path,
    args: &AskArgs,
) -> Result<Option<Value>> {
    // Generated images retain their existing exact question-purpose admission.
    // Ordinary body/decision sources never inherit that separate qualification.
    let _sources = qualify_ask_sources(home, effects, registry, args)?;
    try_ask(home, effects, args)
}

pub fn qualify_ask_sources(
    home: &Path,
    effects: &mut dyn Effects,
    registry: &Path,
    args: &AskArgs,
) -> Result<crate::project::QuestionSourceLease> {
    let ordinary_attachments = !args.dry_run && !enabled(home)?;
    crate::project::qualify_question_sources_with(effects, registry, args, ordinary_attachments)
}

pub fn try_log(
    home: &Path,
    effects: &mut dyn Effects,
    topic: &str,
    text: &str,
    body_file: Option<&Path>,
    notify: bool,
    attach: &[PathBuf],
) -> Result<Option<Value>> {
    if !enabled(home)? {
        return Ok(None);
    }
    let canonical = crate::channel_reports::canonical(topic);
    let title = canonical.unwrap_or(topic);
    let text = match body_file {
        Some(path) => body(path)?.trim().to_owned(),
        None => text.into(),
    };
    send_log(
        home,
        effects,
        title,
        &text,
        None,
        notify && canonical.is_none(),
        attach,
        None,
    )
}

pub fn try_post(
    home: &Path,
    effects: &mut dyn Effects,
    thread: &str,
    body_file: &Path,
    notify: bool,
    attach: &[PathBuf],
) -> Result<Option<Value>> {
    if !enabled(home)? {
        return Ok(None);
    }
    if !numeric_id(thread) {
        return Err(ORIGIN_REQUIRED.into());
    }
    send_log(
        home,
        effects,
        "既存の作業への報告",
        &body(body_file)?,
        Some(thread),
        notify,
        attach,
        None,
    )
}

pub fn try_post_clarification(
    home: &Path,
    effects: &mut dyn Effects,
    thread: &str,
    body_file: &Path,
    notify: bool,
    attach: &[PathBuf],
    manifest: &Path,
) -> Result<Option<Value>> {
    if !enabled(home)? || !numeric_id(thread) || notify || !attach.is_empty() {
        return Err("説明補足には新方式の有効化、元質問、通知なし・添付なしが必要です".into());
    }
    send_log(
        home,
        effects,
        "既存の作業への報告",
        &body(body_file)?,
        Some(thread),
        false,
        &[],
        Some((manifest, false, body_file)),
    )
}

pub fn try_check_clarification(
    home: &Path,
    effects: &mut dyn Effects,
    thread: &str,
    body_file: &Path,
    notify: bool,
    attach: &[PathBuf],
    manifest: &Path,
) -> Result<Option<Value>> {
    if !enabled(home)? || !numeric_id(thread) || notify || !attach.is_empty() {
        return Err("説明補足の確認には元質問と通知なし・添付なしが必要です".into());
    }
    send_log(
        home,
        effects,
        "既存の作業への報告",
        &body(body_file)?,
        Some(thread),
        false,
        &[],
        Some((manifest, true, body_file)),
    )
}

// Association evidence is deliberately separate from the seven original inputs
// that determine log identity; the retry key must not change during migration.
#[allow(clippy::too_many_arguments)]
fn send_log(
    home: &Path,
    effects: &mut dyn Effects,
    title: &str,
    text: &str,
    thread: Option<&str>,
    notify: bool,
    attach: &[PathBuf],
    clarification: Option<(&Path, bool, &Path)>,
) -> Result<Option<Value>> {
    if title.trim().is_empty()
        || text.len() as u64 > INPUT_LIMIT
        || (text.trim().is_empty() && attach.is_empty())
    {
        return Err(INVALID_INPUT.into());
    }
    let runner = runner_storage(home)?;
    let root = home.join("conversation-bridge");
    let check_only = clarification.is_some_and(|(_, check, _)| check);
    // Preflight reads caller files without creating any bridge snapshot. Its
    // digests must identify the exact retained bytes used below.
    let proof = if let Some((manifest, _, _)) = clarification {
        Some(read_bounded(manifest, 16 * 1024)?)
    } else {
        None
    };
    if clarification.is_none() {
        private_directory(&root)?;
    }
    let snapshots = attachments(&root, effects, attach, None, false)?;
    let files: Vec<_> = snapshots
        .iter()
        .map(|file| json!([file.hash, file.extension]))
        .collect();
    let request_for = |body: &str| {
        let identity = json!([
            "normal-log-v1",
            title,
            sha(body.as_bytes()),
            thread,
            notify,
            files
        ]);
        format!("normal-log-{}", sha(identity.to_string().as_bytes()))
    };
    let original_request = request_for(text);
    let original_directory = root.join(&original_request);
    let runner_body = runner
        .home
        .join("conversation-logs")
        .join(format!("{original_request}.txt"));
    let format_report = crate::outbound_format::is_prose(text);
    let raw_reserved = clarification.is_some()
        && (saved_original(&original_directory.join("body.txt"), text)?
            || saved_original(&runner_body, text)?);
    let frozen = if clarification.is_some() {
        // Use the already committed body on recovery. A signed first send is
        // verified against its exact input, without invoking the formatter.
        if raw_reserved {
            None
        } else {
            formatted_body(&original_directory)?
        }
    } else if format_report {
        Some(freeze_body(
            &root,
            &original_directory,
            &runner_body,
            text,
            || effects.format_outbound_body(text),
            |_| Ok(()),
        )?)
    } else {
        None
    };
    let text = frozen.as_deref().unwrap_or(text);
    let request = request_for(text);
    let directory = root.join(&request);
    let body_path = directory.join("body.txt");
    if let Some((manifest, _, source)) = clarification {
        let formatted_path = original_directory.join("formatted/body.txt");
        let inspected_body = match fs::symlink_metadata(&body_path) {
            Ok(_) => {
                if read_bounded(&body_path, INPUT_LIMIT)? != text.as_bytes() {
                    return Err(SAVE_FAILED.into());
                }
                body_path.as_path()
            }
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
                if raw_reserved {
                    &runner_body
                } else if frozen.is_some() {
                    &formatted_path
                } else {
                    source
                }
            }
            Err(_) => return Err(SAVE_FAILED.into()),
        };
        let mut args = runner_args(&runner.config, "log")?;
        args.extend([
            "--request-id".into(),
            request.clone(),
            "--title".into(),
            title.into(),
            "--body-file".into(),
            string_path(inspected_body)?,
            "--thread".into(),
            thread.ok_or(INVALID_INPUT)?.into(),
            "--clarification-file".into(),
            string_path(manifest)?,
            "--check-only".into(),
        ]);
        let checked = execute(effects, &args, false, true)
            .map_err(|_| CLARIFICATION_FAILED)?
            .ok_or(CLARIFICATION_FAILED)?;
        if checked["request_id"] != request
            || checked["body_sha256"] != sha(text.trim_start_matches('\u{feff}').as_bytes())
            || checked["binding_sha256"] != sha(proof.as_ref().ok_or(INVALID_INPUT)?)
        {
            return Err(CLARIFICATION_FAILED.into());
        }
        if check_only {
            return Ok(Some(checked));
        }
        if format_report
            && frozen.is_none()
            && freeze_body(
                &root,
                &original_directory,
                &runner_body,
                text,
                || Ok(text.to_owned()),
                |_| Ok(()),
            )? != text
        {
            // A normal post won the reservation during the authenticated
            // preflight. The proof must match the winning body's bytes.
            return Err(CLARIFICATION_FAILED.into());
        }
    }
    private_directory(&directory)?;
    save_bytes(&root, &body_path, text.as_bytes())?;
    let mut argv = runner_args(&runner.config, "log")?;
    argv.extend([
        "--request-id".into(),
        request,
        "--title".into(),
        title.into(),
        "--body-file".into(),
        string_path(&body_path)?,
    ]);
    if let Some(thread) = thread {
        argv.extend(["--thread".into(), thread.into()]);
    }
    if notify {
        argv.push("--notify".into());
    }
    if clarification.is_some() {
        let bytes = proof.ok_or(INVALID_INPUT)?;
        let path = directory.join(format!("clarification-{}.json", sha(&bytes)));
        save_bytes(&root, &path, &bytes)?;
        argv.extend(["--clarification-file".into(), string_path(&path)?]);
    }
    append_attachments(&root, &directory, snapshots, &mut argv)?;
    let result = execute(effects, &argv, false, false);
    if clarification.is_some() {
        result.map_err(|_| CLARIFICATION_FAILED.to_owned())
    } else {
        result
    }
}

fn saved_original(path: &Path, source: &str) -> Result<bool> {
    match fs::symlink_metadata(path) {
        Ok(_) if read_bounded(path, INPUT_LIMIT)? == source.as_bytes() => Ok(true),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(false),
        _ => Err(SAVE_FAILED.into()),
    }
}

fn formatted_body(original_directory: &Path) -> Result<Option<String>> {
    let dir = original_directory.join("formatted");
    match fs::symlink_metadata(&dir) {
        Ok(info) if info.is_dir() => {}
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        _ => return Err(SAVE_FAILED.into()),
    }
    let output = read_bounded(&dir.join("body.txt"), crate::outbound_format::BODY_LIMIT)?;
    if read_bounded(&dir.join("body.sha256"), 64)? != sha(&output).as_bytes() {
        return Err(SAVE_FAILED.into());
    }
    String::from_utf8(output).map(Some).map_err(|_| SAVE_FAILED.into())
}

// Pin the choice under the original input's ID before forming the send ID.
// Transport and recovery keep their existing hash contract on the sent bytes.
fn freeze_body(
    root: &Path,
    original_directory: &Path,
    runner_body: &Path,
    source: &str,
    format: impl FnOnce() -> Result<String>,
    validate: impl Fn(&str) -> Result<()>,
) -> Result<String> {
    let validate_body = |body: &str| {
        validate(body)?;
        crate::outbound_format::validate(source, body)
    };
    if saved_original(runner_body, source)? {
        // The Runner's existing request takes priority over a local candidate.
        return Ok(source.to_owned());
    }
    if let Some(body) = formatted_body(original_directory)? {
        validate_body(&body)?;
        return Ok(body);
    }
    if saved_original(&original_directory.join("body.txt"), source)? {
        // A previous bridge may already have sent or reserved the raw input.
        return Ok(source.to_owned());
    }
    let body = format().map_err(|_| crate::outbound_format::FAILED)?;
    validate_body(&body)?;
    private_directory(original_directory)?;
    let staging = tempfile::tempdir_in(root).map_err(|_| SAVE_FAILED)?;
    save_bytes(root, &staging.path().join("body.txt"), body.as_bytes())?;
    save_bytes(
        root,
        &staging.path().join("body.sha256"),
        sha(body.as_bytes()).as_bytes(),
    )?;
    // Racing callers use the same complete directory before contacting Go.
    if fs::rename(staging.path(), original_directory.join("formatted")).is_ok() {
        return Ok(body);
    }
    let body = formatted_body(original_directory)?.ok_or(SAVE_FAILED)?;
    validate_body(&body)?;
    Ok(body)
}

fn append_attachments(
    root: &Path,
    directory: &Path,
    snapshots: Vec<Attachment>,
    argv: &mut Vec<String>,
) -> Result<()> {
    for (index, file) in snapshots.into_iter().enumerate() {
        let path = directory.join(format!("attachment-{index}.{}", file.extension));
        install(file.file, &path, &file.hash, file.size)?;
        save_media_source(
            root,
            &directory.join(format!("attachment-{index}.source.json")),
            &file.source,
            &path,
            &file.hash,
            file.size,
        )?;
        argv.extend(["--attach".into(), string_path(&path)?]);
    }
    Ok(())
}
