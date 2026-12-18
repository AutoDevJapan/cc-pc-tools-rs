use crate::core::Result;
use pulldown_cmark::{Event, Parser, Tag};
use std::{
    io::{Read, Seek, Write},
    path::{Path, PathBuf},
    process::{Command, Stdio},
    time::{Duration, Instant},
};

pub(crate) const BODY_LIMIT: u64 = crate::recovery_messages::TEXT_BYTES as u64;
pub(crate) const FAILED: &str = "GoDD Unslopで送信本文を補正できませんでした";

pub(crate) fn is_prose(body: &str) -> bool {
    let text = body.trim_start_matches('\u{feff}').trim();
    // This general-purpose command also carries structured data and quotations.
    // Decision notices and standalone machine payloads keep their original bytes.
    !(text.is_empty()
        || text.starts_with('{')
        || (text.starts_with('[') && serde_json::from_str::<serde_json::Value>(text).is_ok())
        || text.starts_with("#!")
        || text.starts_with("$ ")
        || text.starts_with("PS>")
        || carries_original_text(body.trim_start_matches('\u{feff}'))
        || crate::recovery_messages::log_requires_owner_action(body) != Ok(false))
}

fn carries_original_text(text: &str) -> bool {
    let markers = [
        "<!-- cc-decision",
        "<discord-owner-answer",
        "<discord-original-question",
    ];
    let has_marker = |source: &str| markers.iter().any(|marker| source.contains(marker));
    if !has_marker(text) {
        return false;
    }

    // Scan the original bytes between the parser's code and quote ranges.
    let mut end = 0;
    for (event, range) in Parser::new(text).into_offset_iter() {
        if matches!(
            event,
            Event::Code(_) | Event::Start(Tag::CodeBlock(_) | Tag::BlockQuote(_))
        ) {
            if range.start > end && has_marker(&text[end..range.start]) {
                return true;
            }
            end = end.max(range.end);
        }
    }
    has_marker(&text[end..])
}

pub(crate) fn validate(source: &str, output: &str) -> Result<()> {
    if output.trim().is_empty() || output.len() as u64 > BODY_LIMIT || output.contains('\0') {
        return Err(FAILED.into());
    }
    // The body can control notification or carry a hidden decision record.
    if !is_prose(output)
        || crate::recovery_messages::report_declares_no_action(source)
            != crate::recovery_messages::report_declares_no_action(output)
        || crate::questions::is_question(source.trim_start_matches('\u{feff}'))
            != crate::questions::is_question(output.trim_start_matches('\u{feff}'))
    {
        return Err(FAILED.into());
    }
    Ok(())
}

pub(crate) fn run(body: &str) -> Result<String> {
    format_with(&installed_formatter()?, body, Duration::from_secs(5))
}

fn installed_formatter() -> Result<PathBuf> {
    #[cfg(windows)]
    let name = "godd-unslop.exe";
    #[cfg(not(windows))]
    let name = "godd-unslop";

    // Resolve an installed absolute path so CreateProcess cannot pick up an
    // executable from the submitting work directory.
    #[cfg(windows)]
    {
        let installed = PathBuf::from("D:/CC/Tools/godd-unslop").join(name);
        if installed.is_file() {
            return Ok(installed);
        }
    }
    #[cfg(windows)]
    if let Some(path) = std::env::var_os("USERPROFILE")
        .map(|profile| PathBuf::from(profile).join(".cargo/bin").join(name))
        .filter(|path| path.is_absolute() && path.is_file())
    {
        return Ok(path);
    }
    let paths = std::env::var_os("PATH").ok_or(FAILED)?;
    std::env::split_paths(&paths)
        .filter(|dir| dir.is_absolute())
        .map(|dir| dir.join(name))
        .find(|path| path.is_file())
        .ok_or_else(|| FAILED.into())
}

fn format_with(executable: &Path, body: &str, timeout: Duration) -> Result<String> {
    if body.len() as u64 > BODY_LIMIT {
        return Err(FAILED.into());
    }
    let deadline = Instant::now() + timeout;
    // File-backed handles avoid waiting for a child or descendant to close
    // a pipe. The byte stream on stdin carries the only input.
    let mut stdin = tempfile::tempfile().map_err(|_| FAILED)?;
    stdin.write_all(body.as_bytes()).map_err(|_| FAILED)?;
    stdin.rewind().map_err(|_| FAILED)?;
    let mut stdout = tempfile::tempfile().map_err(|_| FAILED)?;
    let mut command = Command::new(executable);
    command
        .args(["format", "-"])
        .env_clear()
        .stdin(Stdio::from(stdin))
        .stdout(Stdio::from(stdout.try_clone().map_err(|_| FAILED)?))
        .stderr(Stdio::null());
    #[cfg(windows)]
    if let Some(system_root) = std::env::var_os("SystemRoot") {
        command.env("SystemRoot", system_root);
    }
    let (mut child, group) =
        crate::process_guard::Group::spawn(&mut command).map_err(|_| FAILED)?;
    loop {
        if Instant::now() >= deadline
            || stdout
                .metadata()
                .map_or(true, |info| info.len() > BODY_LIMIT)
        {
            break;
        }
        match child.try_wait() {
            Ok(Some(status)) => {
                group.stop(&mut child);
                if !status.success() {
                    return Err(FAILED.into());
                }
                stdout.rewind().map_err(|_| FAILED)?;
                let mut bytes = Vec::new();
                stdout
                    .take(BODY_LIMIT + 1)
                    .read_to_end(&mut bytes)
                    .map_err(|_| FAILED)?;
                if bytes.len() as u64 > BODY_LIMIT {
                    return Err(FAILED.into());
                }
                return String::from_utf8(bytes).map_err(|_| FAILED.into());
            }
            Ok(None) => std::thread::sleep(Duration::from_millis(10)),
            Err(_) => break,
        }
    }
    group.stop(&mut child);
    let _ = child.wait();
    Err(FAILED.into())
}
