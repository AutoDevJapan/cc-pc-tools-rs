use cc_ask::{
    ask_gate::{OwnerOnly, BLOCKED_MESSAGE},
    commands::AskArgs,
    conversation_bridge as bridge,
    core::{Effects, Output, Result},
};
use serde_json::{json, Value};
use std::{
    fs,
    path::{Path, PathBuf},
    process::Command,
};

struct Fixture {
    root: tempfile::TempDir,
    body: PathBuf,
    decision: PathBuf,
}

impl Fixture {
    fn new() -> Self {
        let root = tempfile::tempdir().unwrap();
        let body = root.path().join("source.txt");
        let decision = root.path().join("decision-source.json");
        fs::write(&body, "画面案を選んでください").unwrap();
        fs::write(&decision, json!({"todo_id":2823,"resources":[{"kind":"service","id":"fixture-resource"}],"decision":"direction","scope":{"origin_thread_id":"500","specification":"fixture"}}).to_string()).unwrap();
        fs::write(root.path().join("state.json"), "lost-legacy-sentinel").unwrap();
        fs::write(
            root.path().join("client-projects.txt"),
            "# isolated legacy privacy fixture\n",
        )
        .unwrap();
        fs::write(
            root.path().join("question-recovery-required.json"),
            "recovery-sentinel",
        )
        .unwrap();
        let f = Self {
            root,
            body,
            decision,
        };
        f.mode(r#"{"domain":"discord-conversation-mode-v1","enabled":true}"#);
        f.runner_home(&f.root.path().join("unattended"));
        f
    }
    fn runner_home(&self, home: &Path) {
        let config = self.root.path().join("unattended/config.json");
        fs::create_dir_all(config.parent().unwrap()).unwrap();
        fs::write(
            config,
            json!({"home":home,"project":"cc-pc-tools-rs","since":"2026-10-13T01:00:00Z"})
                .to_string(),
        )
        .unwrap();
    }
    fn mode(&self, value: &str) {
        fs::write(self.root.path().join("conversation-mode.json"), value).unwrap();
    }
    fn ask(&self) -> AskArgs {
        AskArgs {
            title: "画面案の選択".into(),
            body_file: self.body.clone(),
            decision_file: Some(self.decision.clone()),
            owner_only: Some(OwnerOnly::Direction),
            ..Default::default()
        }
    }
    fn unchanged_legacy(&self) {
        assert_eq!(
            fs::read(self.root.path().join("state.json")).unwrap(),
            b"lost-legacy-sentinel"
        );
        assert_eq!(
            fs::read(self.root.path().join("question-recovery-required.json")).unwrap(),
            b"recovery-sentinel"
        );
    }
}

#[derive(Default)]
struct Fake {
    calls: Vec<(Vec<String>, u64)>,
    bodies: Vec<Vec<u8>>,
    format_inputs: Vec<String>,
    format_result: Option<Result<String>>,
    config_rejected: bool,
    config_checks: usize,
    attachments: Vec<Vec<u8>>,
    output: Option<Output>,
    error: bool,
    mutate_source: Option<PathBuf>,
    http_calls: usize,
    guard_calls: Vec<String>,
    deny_images: bool,
    unverified_images: bool,
    guard_image_proof: Option<Value>,
    qualify_images: bool,
    qualification_calls: usize,
    mismatched_qualification: bool,
    busy_once: bool,
    source_proof: Option<Value>,
    try_write_image_on_guard: Option<PathBuf>,
    image_write_was_blocked: bool,
    #[cfg(unix)]
    replace_with_fifo_on_guard: Option<PathBuf>,
    #[cfg(unix)]
    replace_guard_count: usize,
}

fn argument<'a>(args: &'a [String], key: &str) -> &'a str {
    args.windows(2)
        .find(|pair| pair[0] == key)
        .map(|pair| pair[1].as_str())
        .unwrap_or("")
}

#[test]
fn clarification_bridge_preserves_log_identity_and_fixed_evidence() {
    let f = Fixture::new();
    let mut fake = Fake::default();
    let manifest = f.root.path().join("binding.json");
    fs::write(&manifest, r#"{"fixture":"immutable binding"}"#).unwrap();
    bridge::try_post(f.root.path(), &mut fake, "600", &f.body, false, &[]).unwrap();
    let original = fake.calls[0].0.clone();
    bridge::try_post_clarification(
        f.root.path(),
        &mut fake,
        "600",
        &f.body,
        false,
        &[],
        &manifest,
    )
    .unwrap();
    let resumed = &fake.calls[2].0;
    assert_eq!(
        argument(&original, "--request-id"),
        argument(resumed, "--request-id")
    );
    assert_eq!(
        argument(&original, "--body-file"),
        argument(resumed, "--body-file")
    );
    assert_eq!(
        fs::read(argument(resumed, "--clarification-file")).unwrap(),
        fs::read(&manifest).unwrap()
    );
    assert!(bridge::try_post_clarification(
        f.root.path(),
        &mut fake,
        "600",
        &f.body,
        true,
        &[],
        &manifest
    )
    .is_err());
    assert!(bridge::try_post_clarification(
        f.root.path(),
        &mut fake,
        "600",
        &f.body,
        false,
        std::slice::from_ref(&f.body),
        &manifest
    )
    .is_err());
    fs::write(&manifest, "changed").unwrap();
    bridge::try_post_clarification(
        f.root.path(),
        &mut fake,
        "600",
        &f.body,
        false,
        &[],
        &manifest,
    )
    .unwrap();
    assert_eq!(fake.calls.len(), 5);
    assert_eq!(
        argument(&original, "--request-id"),
        argument(&fake.calls[4].0, "--request-id")
    );
    assert_ne!(
        argument(&fake.calls[2].0, "--clarification-file"),
        argument(&fake.calls[4].0, "--clarification-file")
    );
    assert_eq!(fake.http_calls, 0);
    f.mode(r#"{"domain":"discord-conversation-mode-v1","enabled":false}"#);
    assert!(bridge::try_post_clarification(
        f.root.path(),
        &mut fake,
        "600",
        &f.body,
        false,
        &[],
        &manifest
    )
    .is_err());
    f.unchanged_legacy();
}

#[test]
fn clarification_bridge_check_never_turns_check_into_delivery() {
    let f = Fixture::new();
    let mut fake = Fake::default();
    let manifest = f.root.path().join("binding.json");
    fs::write(&manifest, "{}").unwrap();
    bridge::try_post(f.root.path(), &mut fake, "600", &f.body, false, &[]).unwrap();
    let id = argument(&fake.calls[0].0, "--request-id").to_owned();
    fake.output = Some(Output {
        code: 0,
        stdout: json!({"domain":"discord-conversation-v1","request_id":id,
        "check_only":true,"delivery":"not_sent","original_intent_retained":true,
        "body_sha256":format!("{:x}",<sha2::Sha256 as sha2::Digest>::digest(fs::read(&f.body).unwrap())),
        "binding_sha256":format!("{:x}",<sha2::Sha256 as sha2::Digest>::digest(fs::read(&manifest).unwrap()))})
        .to_string(),
        stderr: String::new(),
    });
    let checked = bridge::try_check_clarification(
        f.root.path(),
        &mut fake,
        "600",
        &f.body,
        false,
        &[],
        &manifest,
    )
    .unwrap()
    .unwrap();
    assert_eq!(checked["delivery"], "not_sent");
    assert!(fake.calls[1].0.contains(&"--check-only".into()));
    assert!(!f
        .root
        .path()
        .join("conversation-bridge")
        .join(id)
        .join("clarification.json")
        .exists());
    fake.output = Some(Output {
        code: 0,
        stdout: json!({"domain":"discord-conversation-v1","delivery":"verified"}).to_string(),
        stderr: String::new(),
    });
    assert!(bridge::try_check_clarification(
        f.root.path(),
        &mut fake,
        "600",
        &f.body,
        false,
        &[],
        &manifest
    )
    .is_err());
    f.unchanged_legacy();
}

#[test]
fn clarification_check_does_not_create_missing_original_snapshot() {
    let f = Fixture::new();
    let mut fake = Fake {
        error: true,
        ..Fake::default()
    };
    let manifest = f.root.path().join("binding.json");
    fs::write(&manifest, "{}").unwrap();
    assert!(bridge::try_check_clarification(
        f.root.path(),
        &mut fake,
        "600",
        &f.body,
        false,
        &[],
        &manifest
    )
    .is_err());
    assert!(!f.root.path().join("conversation-bridge").exists());
    assert_eq!(fake.calls.len(), 1);
}

#[test]
fn normal_log_title_cannot_enable_check_mode() {
    let f = Fixture::new();
    let mut fake = Fake::default();
    let result = bridge::try_log(
        f.root.path(),
        &mut fake,
        "--check-only",
        "進捗です。",
        None,
        false,
        &[],
    )
    .unwrap()
    .unwrap();
    assert_eq!(result["delivery"], "verified");
}

impl Effects for Fake {
    fn format_outbound_body(&mut self, body: &str) -> Result<String> {
        self.format_inputs.push(body.to_owned());
        self.format_result
            .clone()
            .unwrap_or_else(|| Ok(body.to_owned()))
    }

    fn http(&mut self, _: &str, _: &str, _: Option<&Value>, _: bool) -> Result<Value> {
        self.http_calls += 1;
        Err("bridge must not use HTTP".into())
    }
    fn run(&mut self, args: &[String], timeout: u64) -> Result<Output> {
        if args.get(4).is_some_and(|value| value == "check-config") {
            assert_eq!(timeout, 10);
            self.config_checks += 1;
            if self.config_rejected {
                return Ok(Output {
                    code: 1,
                    stdout: "conversation unavailable\n".into(),
                    ..Default::default()
                });
            }
            let config: Value =
                serde_json::from_slice(&fs::read(argument(args, "--config")).unwrap()).unwrap();
            return Ok(Output {
                stdout: json!({"domain": "discord-conversation-config-v1", "home": config["home"]}).to_string(),
                ..Default::default()
            });
        }
        if args
            .first()
            .is_some_and(|arg| arg.ends_with("/scrub391.exe"))
        {
            assert_eq!(timeout, 10);
            self.guard_calls.push(argument(args, "--guard-path").into());
            #[cfg(unix)]
            if let Some(path) = self.replace_with_fifo_on_guard.as_ref() {
                if Path::new(argument(args, "--guard-path")) == path {
                    self.replace_guard_count += 1;
                    if self.replace_guard_count == 3 {
                        use std::os::unix::ffi::OsStrExt;
                        let path = self.replace_with_fifo_on_guard.take().unwrap();
                        fs::rename(&path, path.with_extension("held-original")).unwrap();
                        let name = std::ffi::CString::new(path.as_os_str().as_bytes()).unwrap();
                        assert_eq!(unsafe { libc::mkfifo(name.as_ptr(), 0o600) }, 0);
                    }
                }
            }
            if argument(args, "--guard-path").ends_with("generated.png") {
                if let Some(path) = self.try_write_image_on_guard.take() {
                    self.image_write_was_blocked = fs::write(path, b"swapped-image").is_err();
                }
            }
            let is_source = self.source_proof.is_some()
                && !argument(args, "--guard-path").ends_with("generated.png");
            return Ok(Output {
                code: 0,
                stdout: (if is_source {self.source_proof.clone()} else {self.guard_image_proof.clone()}).unwrap_or_else(||
                    json!({"client_resource":self.deny_images,"classification_unverified":self.unverified_images}))
                    .to_string(),
                stderr: String::new(),
            });
        }
        if args.first().is_some_and(|arg| arg == "git") {
            return Ok(Output {
                code: 128,
                ..Default::default()
            });
        }
        if args
            .get(1)
            .is_some_and(|value| value == "--qualify-generated-question-media")
        {
            self.qualification_calls += 1;
            let bytes = fs::read(argument(args, "--path")).unwrap();
            use sha2::{Digest, Sha256};
            let proof = json!({"domain":"owner-generated-question-image-v1","qualified":self.qualify_images,"scope":{"todo_id":if self.mismatched_qualification{3085}else{argument(args,"--question-todo-id").parse::<u64>().unwrap()},"question_sha256":argument(args,"--question-sha256"),"decision_sha256":argument(args,"--decision-sha256"),"owner_id":argument(args,"--question-owner"),"guild_id":argument(args,"--question-guild"),"forum_id":argument(args,"--question-forum")},"sha256":format!("{:x}",Sha256::digest(&bytes)),"size":bytes.len(),"mime":"image/png","extension":"png"});
            return Ok(Output {
                code: 0,
                stdout: proof.to_string(),
                stderr: String::new(),
            });
        }
        self.calls.push((args.to_vec(), timeout));
        if self.busy_once {
            self.busy_once = false;
            return Ok(Output {
                code: 2,
                stdout: "busy\n".into(),
                stderr: String::new(),
            });
        }
        if let Some(path) = self.mutate_source.take() {
            fs::write(path, "changed-after-snapshot").unwrap();
        }
        self.bodies
            .push(fs::read(argument(args, "--body-file")).unwrap());
        for pair in args.windows(2).filter(|pair| pair[0] == "--attach") {
            self.attachments.push(fs::read(&pair[1]).unwrap());
        }
        if self.error {
            return Err("private child body fixture-token private-path".into());
        }
        if let Some(output) = self.output.clone() {
            return Ok(output);
        }
        let request = argument(args, "--request-id");
        let value = if args.last().is_some_and(|arg| arg == "--check-only") {
            use sha2::{Digest, Sha256};
            let text = String::from_utf8(fs::read(argument(args, "--body-file")).unwrap())
                .unwrap()
                .trim_start_matches('\u{feff}')
                .replace("\r\n", "\n")
                .replace('\r', "\n");
            let proof = fs::read(argument(args, "--clarification-file")).unwrap();
            let body_hash = format!("{:x}", Sha256::digest(text.as_bytes()));
            if let Some(expected) = serde_json::from_slice::<Value>(&proof)
                .ok()
                .and_then(|binding| binding["body_sha256"].as_str().map(str::to_owned))
            {
                assert_eq!(expected, body_hash);
            }
            json!({"domain":"discord-conversation-v1","request_id":request,"check_only":true,"delivery":"not_sent","original_intent_retained":true,
                "body_sha256":body_hash,"binding_sha256":format!("{:x}",Sha256::digest(proof))})
        } else if args[4] == "ask" {
            json!({"request_id":request,"phase":"waiting","todo_id":2823,"thread_id":"600","progress_thread_id":"601","wait_requested":true})
        } else {
            json!({"domain":"discord-conversation-v1","delivery":"verified","request_id":request,"thread_id":"600","message_id":"601","reused":false})
        };
        Ok(Output {
            code: 0,
            stdout: value.to_string(),
            stderr: String::new(),
        })
    }
}

#[test]
fn conversation_bridge_mode_requires_exact_two_field_schema_without_activation() {
    let root = tempfile::tempdir().unwrap();
    let absent = root.path().join("absent-home");
    assert!(!bridge::enabled(&absent).unwrap());
    assert!(!absent.exists());
    let f = Fixture::new();
    assert!(bridge::enabled(f.root.path()).unwrap());
    f.mode(r#"{"domain":"discord-conversation-mode-v1","enabled":false}"#);
    assert!(!bridge::enabled(f.root.path()).unwrap());
    for value in [
        "{",
        "null",
        "[]",
        "{}",
        r#"{"domain":"wrong","enabled":true}"#,
        r#"{"domain":"discord-conversation-mode-v1"}"#,
        r#"{"enabled":true}"#,
        r#"{"domain":"discord-conversation-mode-v1","enabled":"true"}"#,
        r#"{"domain":"discord-conversation-mode-v1","enabled":true,"extra":0}"#,
        r#"{"domain":"discord-conversation-mode-v1","enabled":false,"enabled":true}"#,
        r#"{"domain":"wrong","domain":"discord-conversation-mode-v1","enabled":true}"#,
        r#"{"domain":"discord-conversation-mode-v1","enabled":true} {}"#,
    ] {
        f.mode(value);
        assert!(bridge::enabled(f.root.path()).is_err());
        assert_eq!(
            fs::read_to_string(f.root.path().join("conversation-mode.json")).unwrap(),
            value
        );
        f.unchanged_legacy();
    }
    assert!(!f.root.path().join("conversation-bridge").exists());
}

#[test]
fn conversation_bridge_busy_lease_retries_exact_immutable_command() {
    let f = Fixture::new();
    let mut fake = Fake {
        busy_once: true,
        ..Fake::default()
    };
    let result = bridge::try_log(f.root.path(), &mut fake, "進捗", "本文", None, false, &[])
        .unwrap()
        .unwrap();
    assert_eq!(fake.calls.len(), 2);
    assert_eq!(fake.calls[0].0, fake.calls[1].0);
    assert_eq!(fake.http_calls, 0);
    assert_eq!(result["delivery"], "verified");
    f.unchanged_legacy();
}

#[test]
fn conversation_bridge_disabled_and_dry_run_never_start_children_or_snapshot_inputs() {
    let f = Fixture::new();
    let mut fake = Fake::default();
    f.mode(r#"{"domain":"discord-conversation-mode-v1","enabled":false}"#);
    assert!(
        bridge::try_log(f.root.path(), &mut fake, "進捗", "本文", None, false, &[])
            .unwrap()
            .is_none()
    );
    let mut args = f.ask();
    args.body_file = f.root.path().join("missing-body");
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args)
        .unwrap()
        .is_none());
    fs::remove_file(f.root.path().join("conversation-mode.json")).unwrap();
    assert!(
        bridge::try_post(f.root.path(), &mut fake, "500", &args.body_file, false, &[])
            .unwrap()
            .is_none()
    );
    f.mode("malformed-mode");
    args.dry_run = true;
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args)
        .unwrap()
        .is_none());
    assert!(fake.calls.is_empty());
    assert_eq!(fake.http_calls, 0);
    assert!(!f.root.path().join("conversation-bridge").exists());
    f.unchanged_legacy();
}

fn mp4_fixture(size: usize) -> Vec<u8> {
    fn block(name: &[u8; 4], bytes: &[u8]) -> Vec<u8> {
        let mut out = ((bytes.len() + 8) as u32).to_be_bytes().to_vec();
        out.extend_from_slice(name);
        out.extend_from_slice(bytes);
        out
    }
    let mut handler = vec![0; 12];
    handler[8..].copy_from_slice(b"vide");
    let mut out = block(b"ftyp", b"isom\0\0\0\0isommp42");
    out.extend(block(
        b"moov",
        &block(b"trak", &block(b"mdia", &block(b"hdlr", &handler))),
    ));
    out.extend(block(b"mdat", &vec![0; size]));
    out
}

#[test]
fn normal_question_mp4_keeps_original_bytes_and_stable_request() {
    let f = Fixture::new();
    let path = f.root.path().join("review.mp4");
    let original = mp4_fixture(10 * 1024 * 1024 + 1);
    fs::write(&path, &original).unwrap();
    let mut args = f.ask();
    args.attach.push(path.clone());
    let mut fake = Fake::default();
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    let request = argument(&fake.calls[0].0, "--request-id").to_owned();
    assert_eq!(fake.attachments[0], original);
    assert_eq!(
        Path::new(argument(&fake.calls[0].0, "--attach"))
            .extension()
            .unwrap(),
        "mp4"
    );
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    assert_eq!(argument(&fake.calls[1].0, "--request-id"), request);
    assert_eq!(fake.attachments[1], original);
    assert_eq!(fake.http_calls, 0);
    f.unchanged_legacy();
}

#[test]
fn normal_question_mp4_rejects_unqualified_oversize_or_changed_type() {
    let f = Fixture::new();
    let video = f.root.path().join("review.mp4");
    fs::write(&video, mp4_fixture(1)).unwrap();
    let mut args = f.ask();
    args.attach.push(video.clone());
    let mut denied = Fake {
        deny_images: true,
        ..Default::default()
    };
    assert!(bridge::try_ask(f.root.path(), &mut denied, &args).is_err());
    assert!(denied.calls.is_empty());
    assert!(denied.attachments.is_empty());
    assert_eq!(denied.qualification_calls, 0);
    let file = fs::File::create(&video).unwrap();
    file.set_len(20 * 1024 * 1024 + 1).unwrap();
    drop(file);
    let mut fake = Fake::default();
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args).is_err());
    assert!(fake.calls.is_empty());
    assert!(fake.guard_calls.is_empty());
    fs::write(&video, b"\x89PNG\r\n\x1a\nnot-mp4").unwrap();
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args).is_err());
    assert!(fake.calls.is_empty());
    assert_eq!(fake.http_calls, 0);
}

#[test]
fn conversation_bridge_log_forwards_fixed_runner_arguments_and_immutable_body() {
    let f = Fixture::new();
    let mut fake = Fake {
        mutate_source: Some(f.body.clone()),
        ..Default::default()
    };
    let result = bridge::try_log(
        f.root.path(),
        &mut fake,
        "作業の進捗",
        "ignored-text",
        Some(&f.body),
        true,
        &[],
    )
    .unwrap()
    .unwrap();
    assert_eq!(fake.calls.len(), 1);
    let (args, timeout) = &fake.calls[0];
    assert_eq!(
        &args[..3],
        [
            "D:/CC/Tools/discord-ask/unattended-runner.exe",
            "conversation",
            "--config"
        ]
    );
    assert_eq!(
        Path::new(&args[3]),
        f.root.path().join("unattended/config.json")
    );
    assert_eq!(args[4], "log");
    assert_eq!(argument(args, "--title"), "作業の進捗");
    assert!(argument(args, "--thread").is_empty());
    assert!(args.iter().any(|value| value == "--notify"));
    assert_eq!(*timeout, 65);
    assert_eq!(
        fake.bodies,
        vec!["画面案を選んでください".as_bytes().to_vec()]
    );
    assert_ne!(Path::new(argument(args, "--body-file")), f.body);
    assert_eq!(result["delivery"], "verified");
    assert_eq!(fake.http_calls, 0);
    assert!(!result.to_string().contains("画面案を選んでください"));
    f.unchanged_legacy();
}

#[test]
fn topic_log_formats_the_body_once_and_reuses_it_after_a_failed_send() {
    let f = Fixture::new();
    let source = "2.4.1版を確認しました。\n> 2.4.1版を確認して。\n`2.4.1版`";
    let formatted = "バージョン2.4.1を確認しました。\n> 2.4.1版を確認して。\n`2.4.1版`";
    fs::write(&f.body, source).unwrap();
    let mut fake = Fake {
        format_result: Some(Ok(formatted.into())),
        error: true,
        ..Fake::default()
    };

    assert!(bridge::try_log(
        f.root.path(), &mut fake, "2.4.1版", "", Some(&f.body), false, &[]
    ).is_err());
    assert_eq!(fake.format_inputs, [source]);
    assert_eq!(fake.bodies, [formatted.as_bytes()]);
    assert_eq!(argument(&fake.calls[0].0, "--title"), "2.4.1版");
    assert_eq!(fs::read_to_string(&f.body).unwrap(), source);

    fake.error = false;
    fake.format_result = Some(Err("updated formatter is unavailable".into()));
    bridge::try_log(
        f.root.path(), &mut fake, "2.4.1版", "", Some(&f.body), false, &[]
    ).unwrap();
    assert_eq!(fake.format_inputs, [source]);
    assert_eq!(fake.bodies, [formatted.as_bytes(), formatted.as_bytes()]);
    assert_eq!(fake.calls[0].0, fake.calls[1].0);
    assert_eq!(fake.http_calls, 0);
}

#[test]
fn topic_log_formatter_failure_prevents_sending() {
    let f = Fixture::new();
    let mut fake = Fake {
        format_result: Some(Err("private formatter diagnostics".into())),
        ..Fake::default()
    };
    let source = "2.4.1版を確認しました。";
    let error = bridge::try_log(f.root.path(), &mut fake, "進捗", source, None, false, &[])
        .unwrap_err();
    assert!(!error.contains("private formatter diagnostics"));
    assert_eq!(fake.format_inputs, [source]);
    assert!(fake.calls.is_empty());
    assert_eq!(fake.http_calls, 0);
}

#[test]
fn topic_log_preserves_structured_and_purpose_bound_bodies() {
    let samples = [
        r#"{"message":"2.4.1版を確認してください。"}"#,
        "受信した回答の全文です。\n<discord-owner-answer>\n2.4.1版を確認して。\n</discord-owner-answer>",
        "説明です。\n<!-- cc-decision {\"version\":\"2.4.1版\"} -->",
        "回答が必要：2.4.1版を選びますか？\na: 選ぶ\nb: 見送る",
        "#!/bin/sh\nprintf '%s' '2.4.1版を確認してください。'",
        "$ printf '%s' '2.4.1版'",
    ];
    let f = Fixture::new();
    let mut fake = Fake::default();
    for source in samples {
        bridge::try_log(f.root.path(), &mut fake, "進捗", source, None, false, &[]).unwrap();
    }
    assert!(fake.format_inputs.is_empty());
    assert_eq!(fake.bodies, samples.map(str::as_bytes));
}

#[test]
fn topic_log_rejects_a_formatter_that_changes_notification_authority() {
    let f = Fixture::new();
    let mut fake = Fake {
        format_result: Some(Ok("回答が必要：選びますか？\na: 選ぶ\nb: 見送る".into())),
        ..Fake::default()
    };
    assert!(bridge::try_log(
        f.root.path(), &mut fake, "進捗", "対応不要です。\n報告です。", None, false, &[]
    ).is_err());
    assert!(fake.calls.is_empty());
}

#[test]
fn topic_log_retries_a_preexisting_unformatted_body() {
    let f = Fixture::new();
    let mut fake = Fake::default();
    let source = "2.4.1版を確認しました。";
    bridge::try_log(f.root.path(), &mut fake, "進捗", source, None, false, &[]).unwrap();
    let body = Path::new(argument(&fake.calls[0].0, "--body-file"));
    let formatted = body.with_file_name("formatted");
    fs::remove_file(formatted.join("body.txt")).unwrap();
    fs::remove_file(formatted.join("body.sha256")).unwrap();
    fs::remove_dir(formatted).unwrap();
    fake.format_inputs.clear();
    fake.format_result = Some(Err("formatter unavailable".into()));
    bridge::try_log(f.root.path(), &mut fake, "進捗", source, None, false, &[]).unwrap();
    assert!(fake.format_inputs.is_empty());
    assert_eq!(fake.bodies, [source.as_bytes(), source.as_bytes()]);
    assert_eq!(fake.calls[0].0, fake.calls[1].0);
}

#[test]
fn reports_with_a_link_or_acknowledgement_prefix_still_format() {
    let f = Fixture::new();
    let mut fake = Fake::default();
    for prefix in [
        "<https://example.invalid/2.4.1>",
        "受け取りました。",
        "~~~html\n<!-- cc-decision {\"todo_id\":42} -->\n<discord-owner-answer>\n~~~",
        "````txt\n```\n<!-- cc-decision {\"todo_id\":42} -->\n````",
    ] {
        let source = format!("{prefix}\nこのアプリの2.4.1版を確認しました。");
        let formatted = format!("{prefix}\nこのアプリのバージョン2.4.1を確認しました。");
        fake.format_result = Some(Ok(formatted.clone()));
        fs::write(&f.body, &source).unwrap();
        bridge::try_post(f.root.path(), &mut fake, "600", &f.body, false, &[]).unwrap();
        assert_eq!(fake.format_inputs.last(), Some(&source));
        assert_eq!(fake.bodies.last().unwrap(), formatted.as_bytes());
        bridge::try_log(f.root.path(), &mut fake, "進捗", &source, None, false, &[]).unwrap();
        assert_eq!(fake.format_inputs.last(), Some(&source));
        assert_eq!(fake.bodies.last().unwrap(), formatted.as_bytes());
    }
    assert_eq!(fake.calls.len(), 8);
    assert_eq!(fake.http_calls, 0);
}

#[test]
fn log_and_post_format_prose_with_literal_decision_markers() {
    let f = Fixture::new();
    let mut fake = Fake::default();
    let examples = [
        "記入例は `<!-- cc-decision {\"todo_id\":42} -->` です。",
        "記入例は `<!-- cc-decision\n{\"todo_id\":42} -->` です。",
        "> ```html\n> <!-- cc-decision {\"todo_id\":42} -->\n> ```",
    ];
    for example in examples {
        let source = format!("このアプリの2.4.1版を確認しました。\n\n{example}");
        let expected = format!("このアプリのバージョン2.4.1を確認しました。\n\n{example}");
        fake.format_result = Some(Ok(expected.clone()));
        fs::write(&f.body, &source).unwrap();
        let inputs = fake.format_inputs.len();
        let sends = fake.bodies.len();
        bridge::try_log(f.root.path(), &mut fake, "進捗", &source, None, false, &[]).unwrap();
        bridge::try_post(f.root.path(), &mut fake, "600", &f.body, false, &[]).unwrap();
        assert_eq!(fake.format_inputs[inputs..], [source.as_str(); 2]);
        assert_eq!(fake.bodies[sends..], [expected.as_bytes(); 2]);

        let decision = format!("{source}\n\n<!-- cc-decision {{\"todo_id\":42}} -->");
        fs::write(&f.body, &decision).unwrap();
        bridge::try_log(f.root.path(), &mut fake, "進捗", &decision, None, false, &[]).unwrap();
        bridge::try_post(f.root.path(), &mut fake, "600", &f.body, false, &[]).unwrap();
        assert_eq!(fake.format_inputs.len(), inputs + 2);
        assert_eq!(fake.bodies[sends + 2..], [decision.as_bytes(); 2]);
    }
    assert_eq!(fake.http_calls, 0);
}

#[test]
fn invalid_runner_scope_leaves_the_first_valid_body_unreserved() {
    let f = Fixture::new();
    let source = "このアプリの2.4.1版を確認しました。";
    let formatted = "このアプリのバージョン2.4.1を確認しました。";
    fs::write(&f.body, source).unwrap();
    let cfg = f.root.path().join("unattended/config.json");
    let home = f.root.path().join("runner home");
    let mut fake = Fake {
        format_result: Some(Ok("無効な設定で固定してはいけない本文です。".into())),
        config_rejected: true,
        ..Fake::default()
    };

    let mut config = json!({"home": &home, "project": "cc-pc-tools-rs", "since": "2026-10-13T01:00:00Z", "notify_config": 123});
    fs::write(&cfg, config.to_string()).unwrap();
    assert!(
        bridge::try_log(f.root.path(), &mut fake, "進捗", source, None, false, &[]).is_err()
    );
    assert!(bridge::try_post(f.root.path(), &mut fake, "600", &f.body, false, &[]).is_err());
    assert!(bridge::try_ask(f.root.path(), &mut fake, &f.ask()).is_err());
    assert_eq!(fake.config_checks, 3);
    assert!(fake.format_inputs.is_empty());
    assert!(fake.calls.is_empty());
    assert!(!f.root.path().join("conversation-bridge").exists());

    config["notify_config"] = json!("destination.json");
    fs::write(&cfg, config.to_string()).unwrap();
    fake.config_rejected = false;
    fake.format_result = Some(Ok(formatted.into()));
    bridge::try_log(f.root.path(), &mut fake, "進捗", source, None, false, &[]).unwrap();
    bridge::try_post(f.root.path(), &mut fake, "600", &f.body, false, &[]).unwrap();
    bridge::try_ask(f.root.path(), &mut fake, &f.ask()).unwrap();
    assert_eq!(fake.config_checks, 6);
    assert_eq!(fake.format_inputs, [source; 3]);
    assert_eq!(fake.bodies, [formatted.as_bytes(); 3]);
    assert_eq!(fake.http_calls, 0);
}

#[test]
fn pending_go_body_is_reused_from_the_configured_home() {
    let prior = Fixture::new();
    let mut seed = Fake::default();
    bridge::try_post(prior.root.path(), &mut seed, "600", &prior.body, false, &[]).unwrap();
    bridge::try_ask(prior.root.path(), &mut seed, &prior.ask()).unwrap();
    let post_id = argument(&seed.calls[0].0, "--request-id");
    let ask_id = argument(&seed.calls[1].0, "--request-id");

    for folder in ["unattended", "separate runner state"] {
        let f = Fixture::new();
        let home = f.root.path().join(folder);
        f.runner_home(&home);
        let post = home.join("conversation-logs").join(format!("{post_id}.txt"));
        let ask = home.join("conversations").join(ask_id).join("question.txt");
        for (path, body) in [(post, &seed.bodies[0]), (ask, &seed.bodies[1])] {
            fs::create_dir_all(path.parent().unwrap()).unwrap();
            fs::write(path, body).unwrap();
        }
        let mut fake = Fake {
            format_result: Some(Err("existing reservations must reuse their body".into())),
            ..Fake::default()
        };
        bridge::try_post(f.root.path(), &mut fake, "600", &f.body, false, &[]).unwrap();
        bridge::try_ask(f.root.path(), &mut fake, &f.ask()).unwrap();
        assert!(fake.format_inputs.is_empty());
        assert_eq!(fake.bodies, seed.bodies);
        assert_eq!(argument(&fake.calls[0].0, "--request-id"), post_id);
        assert_eq!(argument(&fake.calls[1].0, "--request-id"), ask_id);
        assert_eq!(fake.http_calls, 0);
    }
}

#[test]
fn post_and_ask_recover_the_first_formatted_body() {
    use sha2::{Digest, Sha256};

    let f = Fixture::new();
    let original = "展開手順を補足します。\n2.4.1版の設定を確認しました。";
    let formatted = "展開手順を補足します。\nバージョン2.4.1の設定を確認しました。";
    fs::write(&f.body, original).unwrap();
    let mut fake = Fake {
        format_result: Some(Ok(formatted.into())),
        error: true,
        ..Fake::default()
    };
    assert!(bridge::try_post(f.root.path(), &mut fake, "600", &f.body, false, &[]).is_err());
    let first = fake.calls[0].0.clone();
    let digest = |bytes: &[u8]| format!("{:x}", Sha256::digest(bytes));
    let identity = json!([
        "normal-log-v1",
        "既存の作業への報告",
        digest(formatted.as_bytes()),
        "600",
        false,
        []
    ]);
    let expected_id = format!("normal-log-{}", digest(identity.to_string().as_bytes()));
    assert_eq!(argument(&first, "--request-id"), expected_id);

    let manifest = f.root.path().join("clarification.json");
    fs::write(
        &manifest,
        json!({"body_sha256":digest(formatted.as_bytes())}).to_string(),
    )
    .unwrap();
    fake.error = false;
    fake.format_result = Some(Err("updated formatter is unavailable".into()));
    bridge::try_post_clarification(
        f.root.path(), &mut fake, "600", &f.body, false, &[], &manifest,
    )
    .unwrap();
    for (call, bytes) in fake.calls.iter().zip(&fake.bodies) {
        assert_eq!(argument(&call.0, "--request-id"), expected_id);
        assert_eq!(argument(&call.0, "--body-file"), argument(&first, "--body-file"));
        assert_eq!(bytes, formatted.as_bytes());
    }
    assert_eq!(fake.calls.len(), 3);
    assert_eq!(fake.format_inputs, [original]);
    assert_eq!(fake.http_calls, 0);

    let original = "2.4.1版の画面案を選んでください。";
    let formatted = "バージョン2.4.1の画面案を選んでください。";
    fs::write(&f.body, original).unwrap();
    let mut fake = Fake {
        format_result: Some(Ok(formatted.into())),
        error: true,
        ..Fake::default()
    };
    let mut own_ask = f.ask();
    own_ask.scheduler_item = Some(2823);
    own_ask.scheduler_job = Some("own-job".into());
    assert!(bridge::try_ask(f.root.path(), &mut fake, &own_ask).is_err());
    fake.error = false;
    fake.format_result = Some(Err("updated formatter is unavailable".into()));
    bridge::try_ask(f.root.path(), &mut fake, &own_ask).unwrap();
    assert_eq!(fake.calls[0].0, fake.calls[1].0);
    assert_eq!(fake.format_inputs, [original]);
    assert_eq!(fake.bodies, [formatted.as_bytes(), formatted.as_bytes()]);
    let args = &fake.calls[0].0;
    let decision: Value = serde_json::from_slice(&fs::read(&f.decision).unwrap()).unwrap();
    let decision_hash = digest(&fs::read(argument(args, "--decision-file")).unwrap());
    assert_eq!(
        serde_json::from_slice::<Value>(&fs::read(argument(args, "--decision-file")).unwrap())
            .unwrap(),
        decision
    );
    let identity = json!([
        "normal-ask-v1",
        digest(formatted.as_bytes()),
        decision_hash,
        2823,
        "画面案の選択",
        "500"
    ]);
    assert_eq!(
        argument(args, "--request-id"),
        format!("normal-ask-{}", digest(identity.to_string().as_bytes()))
    );
    assert_eq!(fs::read_to_string(&f.body).unwrap(), original);

    let mut ask = f.ask();
    let image = f.root.path().join("attachment.png");
    let image_bytes = b"\x89PNG\r\n\x1a\nfixture-original";
    fs::write(&image, image_bytes).unwrap();
    ask.attach = vec![image];
    fake.format_inputs.clear();
    fake.bodies.clear();
    fake.attachments.clear();
    bridge::try_ask(f.root.path(), &mut fake, &ask).unwrap();
    assert!(fake.format_inputs.is_empty());
    assert_eq!(fake.bodies, [original.as_bytes()]);
    assert_eq!(fake.attachments, [image_bytes.to_vec()]);
}

#[test]
fn rejected_asks_leave_the_first_valid_body_unreserved() {
    let f = Fixture::new();
    let valid = f.ask();
    let decision = fs::read(&f.decision).unwrap();
    let mut fake = Fake {
        format_result: Some(Ok("先に保存してはいけない本文です。".into())),
        ..Fake::default()
    };

    for (item, job) in [
        (Some(3277), None),
        (None, Some("job-3277")),
        (Some(0), Some("job-3277")),
        (Some(3277), Some("invalid job")),
    ] {
        let mut args = valid.clone();
        args.scheduler_item = item;
        args.scheduler_job = job.map(str::to_owned);
        assert!(bridge::try_ask(f.root.path(), &mut fake, &args).is_err());
        assert!(!f.root.path().join("conversation-bridge").exists());
    }

    let mut args = valid.clone();
    args.title = "行をまたぐ\nタイトル".into();
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args).is_err());
    let original = fs::read(&f.body).unwrap();
    fs::write(&f.body, "展開先を選んでください。<@123>").unwrap();
    assert!(bridge::try_ask(f.root.path(), &mut fake, &valid).is_err());
    fs::write(&f.body, original).unwrap();
    let mut args = valid.clone();
    args.thread = Some("000000000000000000500".into());
    let mut long_origin: Value = serde_json::from_slice(&decision).unwrap();
    long_origin["scope"]["origin_thread_id"] = json!(args.thread);
    fs::write(&f.decision, long_origin.to_string()).unwrap();
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args).is_err());
    fs::write(&f.decision, r#"{"todo_id":2823,"scope":{"origin_thread_id":"500"}}"#).unwrap();
    assert!(bridge::try_ask(f.root.path(), &mut fake, &valid).is_err());
    fs::write(&f.decision, &decision).unwrap();
    assert!(fake.format_inputs.is_empty());
    assert!(fake.calls.is_empty());
    assert!(!f.root.path().join("conversation-bridge").exists());

    let mut actor = valid.clone();
    actor.scheduler_item = Some(3277);
    actor.scheduler_job = Some("unverified-job".into());
    fake.error = true;
    assert!(bridge::try_ask(f.root.path(), &mut fake, &actor).is_err());
    assert!(fake.format_inputs.is_empty());
    assert_eq!(
        fs::read_dir(f.root.path().join("conversation-bridge"))
            .unwrap()
            .count(),
        0,
    );
    fake.calls.clear();
    fake.bodies.clear();
    fake.error = false;

    let mut args = valid;
    args.owner_only = None;
    fake.format_result = Some(Ok("Chromeで検査してもよろしいですか？".into()));
    assert_eq!(
        bridge::try_ask(f.root.path(), &mut fake, &args).unwrap_err(),
        BLOCKED_MESSAGE,
    );
    assert!(fake.calls.is_empty());
    assert_eq!(
        fs::read_dir(f.root.path().join("conversation-bridge"))
            .unwrap()
            .count(),
        0,
    );

    fake.format_result = Some(Ok("画面案を選んでください。<@123>".into()));
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args).is_err());
    assert!(fake.calls.is_empty());
    assert_eq!(
        fs::read_dir(f.root.path().join("conversation-bridge"))
            .unwrap()
            .count(),
        0,
    );

    let accepted = "画面案を選んでください。";
    fake.format_result = Some(Ok(accepted.into()));
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    assert_eq!(fake.bodies, [accepted.as_bytes()]);
    assert_eq!(fake.calls.len(), 1);
    assert_eq!(fake.http_calls, 0);
}

#[test]
fn bom_owner_action_reports_keep_the_original_body() {
    let f = Fixture::new();
    let body = "\u{feff}回答が必要：展開先を選びますか？\na: 既存のフォルダー\nb: 新しいフォルダー";
    fs::write(&f.body, body).unwrap();
    let mut fake = Fake {
        format_result: Some(Err("must not run for an owner action".into())),
        ..Fake::default()
    };
    bridge::try_log(f.root.path(), &mut fake, "展開先", "", Some(&f.body), true, &[]).unwrap();
    bridge::try_post(f.root.path(), &mut fake, "600", &f.body, true, &[]).unwrap();
    assert!(fake.format_inputs.is_empty());
    assert_eq!(fake.bodies, [body.as_bytes(), body.as_bytes()]);
    assert!(fake.calls.iter().all(|(args, _)| args.iter().any(|arg| arg == "--notify")));
    bridge::try_ask(f.root.path(), &mut fake, &f.ask()).unwrap();
    let mut own_ask = f.ask();
    own_ask.scheduler_item = Some(2823);
    own_ask.scheduler_job = Some("own-job".into());
    bridge::try_ask(f.root.path(), &mut fake, &own_ask).unwrap();
    assert_eq!(fake.bodies.last().unwrap(), body.as_bytes());
    assert!(fake.format_inputs.is_empty());
}

#[test]
fn conversation_bridge_log_identity_uses_content_title_notify_and_image_bytes() {
    let f = Fixture::new();
    let other_body = f.root.path().join("other-body.txt");
    fs::write(&other_body, "画面案を選んでください\r\n").unwrap();
    let first_image = f.root.path().join("first.png");
    let other_image = f.root.path().join("renamed.png");
    fs::write(&first_image, b"\x89PNG\r\n\x1a\nfixture-one").unwrap();
    fs::copy(&first_image, &other_image).unwrap();
    let mut fake = Fake::default();
    let mut ids = Vec::new();
    for (title, body_file, notify, image) in [
        ("進捗", &f.body, false, &first_image),
        ("進捗", &other_body, false, &other_image),
        ("別の進捗", &f.body, false, &first_image),
        ("進捗", &f.body, true, &first_image),
    ] {
        bridge::try_log(
            f.root.path(),
            &mut fake,
            title,
            "",
            Some(body_file),
            notify,
            std::slice::from_ref(image),
        )
        .unwrap();
        ids.push(argument(&fake.calls.last().unwrap().0, "--request-id").to_owned());
    }
    assert_eq!(ids.len(), 4);
    assert_eq!(ids[0], ids[1]);
    assert_ne!(ids[0], ids[2]);
    assert_ne!(ids[0], ids[3]);
    fs::write(&first_image, b"\x89PNG\r\n\x1a\nfixture-two").unwrap();
    bridge::try_log(
        f.root.path(),
        &mut fake,
        "進捗",
        "",
        Some(&f.body),
        false,
        &[first_image],
    )
    .unwrap();
    assert_ne!(
        ids[0],
        argument(&fake.calls.last().unwrap().0, "--request-id")
    );
    fs::write(&f.body, "別の本文").unwrap();
    bridge::try_log(
        f.root.path(),
        &mut fake,
        "進捗",
        "",
        Some(&f.body),
        false,
        &[other_image],
    )
    .unwrap();
    assert_ne!(
        ids[0],
        argument(&fake.calls.last().unwrap().0, "--request-id")
    );
    assert_eq!(fake.http_calls, 0);
    f.unchanged_legacy();
}

#[test]
fn conversation_bridge_images_use_same_hashed_snapshot_and_videos_audio_are_rejected() {
    let f = Fixture::new();
    let image = f.root.path().join("source.png");
    let bytes = b"\x89PNG\r\n\x1a\nfixture-image";
    fs::write(&image, bytes).unwrap();
    let mut fake = Fake {
        mutate_source: Some(image.clone()),
        ..Default::default()
    };
    bridge::try_log(
        f.root.path(),
        &mut fake,
        "進捗",
        "本文",
        None,
        false,
        std::slice::from_ref(&image),
    )
    .unwrap();
    assert_eq!(fake.attachments, vec![bytes.to_vec()]);
    let args = &fake.calls[0].0;
    assert_ne!(Path::new(argument(args, "--attach")), image);
    let snapshot = Path::new(argument(args, "--attach"));
    let receipt: Value =
        serde_json::from_slice(&fs::read(snapshot.with_extension("source.json")).unwrap()).unwrap();
    assert_eq!(receipt["domain"], "discord-conversation-media-source-v1");
    assert_eq!(
        Path::new(receipt["source_path"].as_str().unwrap()),
        fs::canonicalize(&image).unwrap()
    );
    assert_eq!(
        Path::new(receipt["snapshot_path"].as_str().unwrap()),
        snapshot
    );
    assert_eq!(receipt["size"], bytes.len());
    assert!(receipt["sha256"]
        .as_str()
        .is_some_and(|hash| hash.len() == 64));
    for extension in ["mp4", "mp3", "zip", "exe", "md"] {
        let path = f.root.path().join(format!("unsupported.{extension}"));
        fs::write(&path, "fixture").unwrap();
        assert!(bridge::try_log(
            f.root.path(),
            &mut fake,
            "進捗",
            "本文",
            None,
            false,
            &[path]
        )
        .is_err());
    }
    assert_eq!(fake.calls.len(), 1);
    assert_eq!(fake.guard_calls.len(), 1);
    // This wrapper never claims the sender's independent image protection succeeded.
    assert_eq!(fake.http_calls, 0);
}

#[test]
fn conversation_bridge_media_size_limits_precede_any_copy_or_guard() {
    for total_limit in [false, true] {
        let f = Fixture::new();
        let mut paths = Vec::new();
        for index in 0..if total_limit { 3 } else { 1 } {
            let path = f.root.path().join(format!("image-{index}.png"));
            let file = fs::File::create(&path).unwrap();
            file.set_len(if total_limit {
                8 * 1024 * 1024
            } else {
                10 * 1024 * 1024 + 1
            })
            .unwrap();
            paths.push(path);
        }
        let mut fake = Fake::default();
        assert!(bridge::try_log(
            f.root.path(),
            &mut fake,
            "進捗",
            "本文",
            None,
            false,
            &paths
        )
        .is_err());
        assert!(fake.calls.is_empty());
        assert!(fake.guard_calls.is_empty());
        assert_eq!(
            fs::read_dir(f.root.path().join("conversation-bridge"))
                .unwrap()
                .count(),
            0
        );
    }
}

#[test]
fn conversation_bridge_media_provenance_is_immutable_across_same_byte_aliases() {
    let f = Fixture::new();
    let first = f.root.path().join("first.png");
    let second = f.root.path().join("second.png");
    fs::write(&first, b"\x89PNG\r\n\x1a\nfixture").unwrap();
    fs::copy(&first, &second).unwrap();
    let mut fake = Fake::default();
    bridge::try_log(
        f.root.path(),
        &mut fake,
        "進捗",
        "本文",
        None,
        false,
        std::slice::from_ref(&first),
    )
    .unwrap();
    let receipt = Path::new(argument(&fake.calls[0].0, "--attach")).with_extension("source.json");
    let original = fs::read(&receipt).unwrap();
    bridge::try_log(
        f.root.path(),
        &mut fake,
        "進捗",
        "本文",
        None,
        false,
        &[second],
    )
    .unwrap();
    assert_eq!(
        argument(&fake.calls[0].0, "--request-id"),
        argument(&fake.calls[1].0, "--request-id")
    );
    assert_eq!(fs::read(&receipt).unwrap(), original);
    fs::write(&receipt, b"{}").unwrap();
    assert!(bridge::try_log(
        f.root.path(),
        &mut fake,
        "進捗",
        "本文",
        None,
        false,
        &[first]
    )
    .is_err());
    assert_eq!(fake.calls.len(), 2);
    assert_eq!(fs::read(&receipt).unwrap(), b"{}");
}

#[test]
fn conversation_bridge_media_cannot_hide_sensitive_original_components() {
    let f = Fixture::new();
    let directory = f.root.path().join("private-secrets");
    fs::create_dir(&directory).unwrap();
    let source = directory.join("image.png");
    fs::write(&source, b"\x89PNG\r\n\x1a\nfixture").unwrap();
    let mut fake = Fake::default();
    assert!(bridge::try_log(
        f.root.path(),
        &mut fake,
        "進捗",
        "本文",
        None,
        false,
        &[source]
    )
    .is_err());
    assert!(fake.calls.is_empty());
    assert!(fake.guard_calls.is_empty());
}

#[test]
fn conversation_bridge_protected_source_never_reaches_the_go_sender() {
    let f = Fixture::new();
    let image = f.root.path().join("source.png");
    fs::write(&image, b"\x89PNG\r\n\x1a\nfixture-image").unwrap();
    let mut fake = Fake {
        deny_images: true,
        ..Default::default()
    };
    assert!(bridge::try_log(
        f.root.path(),
        &mut fake,
        "進捗",
        "本文",
        None,
        false,
        &[image]
    )
    .is_err());
    assert_eq!(fake.guard_calls.len(), 1);
    assert!(fake.calls.is_empty());
    assert_eq!(fake.http_calls, 0);
    f.unchanged_legacy();
}

#[test]
fn conversation_bridge_post_preserves_explicit_thread_and_different_thread_changes_identity() {
    let f = Fixture::new();
    let mut fake = Fake::default();
    for thread in ["500", "501"] {
        bridge::try_post(f.root.path(), &mut fake, thread, &f.body, false, &[]).unwrap();
    }
    assert_eq!(fake.calls.len(), 2);
    assert_eq!(argument(&fake.calls[0].0, "--thread"), "500");
    assert_eq!(argument(&fake.calls[1].0, "--thread"), "501");
    assert_ne!(
        argument(&fake.calls[0].0, "--request-id"),
        argument(&fake.calls[1].0, "--request-id")
    );
    assert_eq!(argument(&fake.calls[0].0, "--title"), "既存の作業への報告");
    assert!(!fake.calls[0].0.iter().any(|value| value == "--notify"));
    assert!(bridge::try_post(f.root.path(), &mut fake, "0", &f.body, false, &[]).is_err());
    assert_eq!(fake.calls.len(), 2);
    f.unchanged_legacy();
}

#[test]
fn conversation_bridge_ask_keeps_gate_decision_origin_and_canonical_wait() {
    let f = Fixture::new();
    fs::write(&f.body, "検査の許可をお願いします").unwrap();
    let mut fake = Fake::default();
    let mut args = f.ask();
    args.title = "Chromeの検査の許可".into();
    args.owner_only = None;
    assert_eq!(
        bridge::try_ask(f.root.path(), &mut fake, &args).unwrap_err(),
        BLOCKED_MESSAGE
    );
    assert!(fake.calls.is_empty());
    assert!(!f.root.path().join("conversation-bridge").exists());
    args.owner_only = Some(OwnerOnly::Direction);
    args.thread = Some("500".into());
    let result = bridge::try_ask(f.root.path(), &mut fake, &args)
        .unwrap()
        .unwrap();
    assert_eq!(fake.calls.len(), 1);
    let argv = &fake.calls[0].0;
    assert_eq!(argv[4], "ask");
    assert_eq!(argument(argv, "--todo-id"), "2823");
    assert_eq!(argument(argv, "--origin-thread"), "500");
    assert_eq!(argument(argv, "--title"), args.title);
    assert!(argv.iter().any(|value| value == "--wait"));
    assert_ne!(Path::new(argument(argv, "--decision-file")), f.decision);
    let saved: Value =
        serde_json::from_slice(&fs::read(argument(argv, "--decision-file")).unwrap()).unwrap();
    assert_eq!(saved["todo_id"], 2823);
    assert_eq!(saved["scope"]["origin_thread_id"], "500");
    assert_eq!(result["phase"], "waiting");
    assert!(!result.to_string().contains("画面案を選んでください"));
    f.unchanged_legacy();
}

#[test]
fn qualified_bridge_missing_registry_checks_sources_before_enabled_dispatch() {
    let f = Fixture::new();
    let missing = f.root.path().join("absent-client-list.txt");
    let mut args = f.ask();
    args.cwd = Some("D:/repos/KaraokeMaker".into());
    let allow = json!({"ok":true,"access_allowed":true,"client_resource":false,"classification_unverified":false});
    let mut fake = Fake {
        source_proof: Some(allow),
        ..Default::default()
    };
    let result = bridge::try_qualified_ask(f.root.path(), &mut fake, &missing, &args)
        .unwrap()
        .unwrap();
    assert_eq!(result["phase"], "waiting");
    assert_eq!(fake.calls.len(), 1);
    assert_eq!(fake.bodies[0], fs::read(&f.body).unwrap());
    assert!(fake.guard_calls.len() >= 3);
    assert_eq!(fake.http_calls, 0);
    f.unchanged_legacy();
}

#[test]
fn qualified_bridge_denies_unknown_protected_secret_before_snapshots_and_children() {
    for variant in ["protected", "unknown", "guard_unavailable", "secret"] {
        let f = Fixture::new();
        let missing = f.root.path().join("absent-client-list.txt");
        let mut args = f.ask();
        args.cwd = Some(
            if variant == "unknown" {
                "D:/unknown-root"
            } else {
                "D:/repos/KaraokeMaker"
            }
            .into(),
        );
        if variant == "secret" {
            fs::write(&f.body, "password=synthetic-private-value").unwrap();
        }
        let proof = match variant {
            "protected" => {
                json!({"ok":true,"access_allowed":false,"client_resource":true,"classification_unverified":false})
            }
            "guard_unavailable" => {
                json!({"ok":true,"client_resource":false,"classification_unverified":false})
            }
            _ => {
                json!({"ok":true,"access_allowed":true,"client_resource":false,"classification_unverified":false})
            }
        };
        let mut fake = Fake {
            source_proof: Some(proof),
            ..Default::default()
        };
        assert!(bridge::try_qualified_ask(f.root.path(), &mut fake, &missing, &args).is_err());
        assert!(fake.calls.is_empty(), "{variant}");
        assert_eq!(fake.http_calls, 0);
        assert!(!f.root.path().join("conversation-bridge").exists());
        f.unchanged_legacy();
    }
}

#[test]
fn conversation_bridge_ask_identity_is_stable_across_json_key_order_and_body_path() {
    let f = Fixture::new();
    let mut fake = Fake::default();
    let mut args = f.ask();
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    let first = argument(&fake.calls[0].0, "--request-id").to_owned();
    let mut value: Value = serde_json::from_slice(&fs::read(&f.decision).unwrap()).unwrap();
    value.as_object_mut().unwrap().sort_keys();
    fs::write(&f.decision, serde_json::to_string_pretty(&value).unwrap()).unwrap();
    let other_body = f.root.path().join("same-body.txt");
    fs::copy(&f.body, &other_body).unwrap();
    args.body_file = other_body;
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    assert_eq!(first, argument(&fake.calls[1].0, "--request-id"));
    args.title = "別の画面案の選択".into();
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    assert_ne!(first, argument(&fake.calls[2].0, "--request-id"));
    assert_eq!(fake.calls.len(), 3);
}

#[test]
fn conversation_bridge_resumed_actor_keeps_original_question_identity() {
    let f = Fixture::new();
    let mut fake = Fake::default();
    let mut args = f.ask();
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    let original = fake.calls[0].0.clone();
    args.scheduler_item = Some(3277);
    args.scheduler_job = Some("actual-job-3277".into());
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    let resumed = &fake.calls[1].0;
    for key in [
        "--request-id",
        "--todo-id",
        "--body-file",
        "--decision-file",
    ] {
        assert_eq!(argument(&original, key), argument(resumed, key));
    }
    assert_eq!(argument(resumed, "--scheduler-item"), "3277");
    assert_eq!(argument(resumed, "--scheduler-job"), "actual-job-3277");
    f.unchanged_legacy();
}

#[test]
fn conversation_bridge_exposes_only_fixed_failure_stages() {
    for stage in [
        "actor_scope",
        "sender_origin_scope",
        "sender_source_scope",
        "sender_busy",
        "sender_network",
        "sender_rate_limited",
        "sender_deadline",
        "task_scope",
        "original_task",
        "input_mismatch",
        "send_pending",
        "verification_pending",
        "wait_pending",
    ] {
        let f = Fixture::new();
        let mut fake = Fake {
            output: Some(Output {
                code: 1,
                stdout: format!("conversation unavailable: {stage}\n"),
                stderr: "private question and token".into(),
            }),
            ..Fake::default()
        };
        let error = bridge::try_ask(f.root.path(), &mut fake, &f.ask()).unwrap_err();
        assert!(error.ends_with(&format!("[conversation:{stage}]")));
        assert!(!error.contains("private"));
    }
}

#[test]
fn conversation_bridge_duplicate_returns_original_question_url_without_claiming_a_new_wait() {
    let f = Fixture::new();
    let mut fake=Fake{output:Some(Output{code:0,stdout:json!({"request_id":"original-question","todo_id":2823,"phase":"duplicate","wait_requested":false,"outcome":"existing_question_images_differ","thread_id":"600","url":"https://discord.com/channels/100/600"}).to_string(),stderr:String::new()}),..Default::default()};
    let result = bridge::try_ask(f.root.path(), &mut fake, &f.ask())
        .unwrap()
        .unwrap();
    assert_eq!(result["phase"], "duplicate");
    assert_eq!(result["url"], "https://discord.com/channels/100/600");
    assert_eq!(result["wait_requested"], false);
    f.unchanged_legacy();
}

#[test]
fn conversation_bridge_question_qualification_is_scoped_and_never_reclassifies_the_source() {
    let f = Fixture::new();
    let image = f.root.path().join("generated.png");
    let bytes = b"\x89PNG\r\n\x1a\nnew-design";
    fs::write(&image, bytes).unwrap();
    let mut decision: Value = serde_json::from_slice(&fs::read(&f.decision).unwrap()).unwrap();
    decision["owner"] = json!("100");
    decision["guild"] = json!("101");
    decision["parent"] = json!("102");
    fs::write(&f.decision, decision.to_string()).unwrap();
    let mut args = f.ask();
    args.attach.push(image);
    let mut fake = Fake {
        deny_images: true,
        unverified_images: true,
        qualify_images: true,
        ..Default::default()
    };
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    assert_eq!(fake.qualification_calls, 1);
    assert_eq!(fake.attachments, vec![bytes.to_vec()]);
    assert!(fake.deny_images && fake.unverified_images);
    fake.mismatched_qualification = true;
    let sent = fake.calls.len();
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args).is_err());
    assert_eq!(fake.calls.len(), sent);
    let mut log = Fake {
        deny_images: true,
        unverified_images: true,
        qualify_images: true,
        ..Default::default()
    };
    assert!(bridge::try_log(
        f.root.path(),
        &mut log,
        "進捗",
        "本文",
        None,
        false,
        &args.attach
    )
    .is_err());
    assert_eq!(log.qualification_calls, 0);
    f.unchanged_legacy();
}

#[test]
fn conversation_bridge_ask_carries_guarded_images_with_stable_provenance() {
    let f = Fixture::new();
    let image = f.root.path().join("question.png");
    let bytes = b"\x89PNG\r\n\x1a\nquestion-image";
    fs::write(&image, bytes).unwrap();
    let mut args = f.ask();
    args.attach.push(image.clone());
    let mut fake = Fake::default();
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    assert_eq!(fake.attachments, vec![bytes.to_vec()]);
    assert_eq!(fake.guard_calls.len(), 1);
    let first = argument(&fake.calls[0].0, "--request-id").to_owned();
    let saved = Path::new(argument(&fake.calls[0].0, "--attach"));
    let receipt: Value =
        serde_json::from_slice(&fs::read(saved.with_extension("source.json")).unwrap()).unwrap();
    assert_eq!(
        Path::new(receipt["source_path"].as_str().unwrap()),
        fs::canonicalize(&image).unwrap()
    );
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    assert_eq!(argument(&fake.calls[1].0, "--request-id"), first);
    fs::write(&image, b"\x89PNG\r\n\x1a\nnew-question-image").unwrap();
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    assert_ne!(argument(&fake.calls[2].0, "--request-id"), first);
    f.unchanged_legacy();
}

#[test]
fn conversation_bridge_ask_rejects_missing_decision_mismatched_origins_and_missing_images() {
    let f = Fixture::new();
    let mut fake = Fake::default();
    let mut args = f.ask();
    args.decision_file = None;
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args)
        .unwrap_err()
        .contains("--decision-file"));
    args.decision_file = Some(f.decision.clone());
    args.thread = Some("501".into());
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args).is_err());
    args.thread = None;
    for value in [
        json!({"todo_id":0,"origin_thread_id":"500"}),
        json!({"todo_id":"2823","origin_thread_id":"500"}),
        json!({"todo_id":2823}),
        json!({"todo_id":2823,"origin_thread_id":"500","scope":{"origin_thread_id":"501"}}),
    ] {
        fs::write(&f.decision, value.to_string()).unwrap();
        assert!(bridge::try_ask(f.root.path(), &mut fake, &args).is_err());
    }
    fs::write(
        &f.decision,
        json!({"todo_id":2823,"origin_thread_id":"500"}).to_string(),
    )
    .unwrap();
    args.attach.push(f.root.path().join("image.png"));
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args).is_err());
    assert!(fake.calls.is_empty());
    f.unchanged_legacy();
}

#[test]
fn conversation_bridge_failures_never_fallback_or_expose_child_text_and_paths() {
    let f = Fixture::new();
    let private = "private-question-body fixture-token attachment-private-path";
    let mut fake = Fake {
        output: Some(Output {
            code: 1,
            stdout: private.into(),
            stderr: private.into(),
        }),
        ..Default::default()
    };
    let error =
        bridge::try_log(f.root.path(), &mut fake, "進捗", "本文", None, false, &[]).unwrap_err();
    assert!(!error.contains("private"));
    assert!(!error.contains("fixture-token"));
    assert_eq!(fake.calls.len(), 1);
    fake.output = None;
    fake.error = true;
    assert_eq!(
        bridge::try_log(f.root.path(), &mut fake, "進捗", "本文", None, false, &[]).unwrap_err(),
        error
    );
    assert_eq!(fake.calls.len(), 2);
    assert_eq!(
        argument(&fake.calls[0].0, "--request-id"),
        argument(&fake.calls[1].0, "--request-id")
    );
    assert_eq!(fake.http_calls, 0);
    fake.error = false;
    fake.output = Some(Output { code:0, stdout:json!({"domain":"discord-conversation-v1","delivery":"verified","request_id":"fixture-request","thread_id":"600","body":private,"intent":{"body":private},"body_file":private,"decision_file":private,"attachments":[private],"title":private,"token":private}).to_string(), stderr:private.into() });
    let result = bridge::try_log(f.root.path(), &mut fake, "進捗", "本文", None, false, &[])
        .unwrap()
        .unwrap();
    assert_eq!(
        result,
        json!({"domain":"discord-conversation-v1","delivery":"verified","request_id":"fixture-request","thread_id":"600"})
    );
    f.unchanged_legacy();
}

#[test]
fn conversation_bridge_changed_saved_snapshot_prevents_another_child() {
    let f = Fixture::new();
    let mut fake = Fake::default();
    bridge::try_log(f.root.path(), &mut fake, "進捗", "本文", None, false, &[]).unwrap();
    fs::write(
        argument(&fake.calls[0].0, "--body-file"),
        "changed-snapshot",
    )
    .unwrap();
    assert!(bridge::try_log(f.root.path(), &mut fake, "進捗", "本文", None, false, &[]).is_err());
    assert_eq!(fake.calls.len(), 1);
    assert_eq!(fake.http_calls, 0);
    f.unchanged_legacy();
}

fn binary(f: &Fixture) -> Command {
    let mut command = Command::new(env!("CARGO_BIN_EXE_discord_ask"));
    command
        .env("CC_ASK_HOME", f.root.path())
        .env(
            "CC_ASK_CLIENT_PROJECTS",
            f.root.path().join("client-projects.txt"),
        )
        .env("CC_ASK_CONFIG", f.root.path().join("missing-config.json"));
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        command.creation_flags(0x08000000);
    }
    command
}

#[test]
fn conversation_bridge_cli_invalid_mode_fails_before_legacy_config_or_api() {
    let f = Fixture::new();
    f.mode("malformed-mode");
    let output = binary(&f)
        .args(["log", "--topic", "進捗", "--text", "本文"])
        .output()
        .unwrap();
    assert!(!output.status.success());
    assert!(output.stdout.is_empty());
    assert!(String::from_utf8_lossy(&output.stderr).contains("新しい質問・報告の設定が不正"));
    assert!(!f.root.path().join("conversation-bridge").exists());
    f.unchanged_legacy();
}

#[test]
fn conversation_bridge_cli_gate_precedes_enabled_mode_and_dry_run_uses_legacy_path() {
    let f = Fixture::new();
    fs::write(&f.body, "検査の許可をお願いします").unwrap();
    let output = binary(&f)
        .args(["ask", "--title", "Chromeの検査の許可", "--body-file"])
        .arg(&f.body)
        .output()
        .unwrap();
    assert_eq!(output.status.code(), Some(78));
    assert!(output.stdout.is_empty());
    assert!(String::from_utf8_lossy(&output.stderr).contains("聞かずに進めること"));
    f.mode("malformed-mode");
    let output = binary(&f)
        .args(["ask", "--title", "画面案の選択", "--body-file"])
        .arg(&f.body)
        .args(["--dry-run", "--owner-only", "direction"])
        .output()
        .unwrap();
    assert!(!output.status.success());
    assert!(output.stdout.is_empty());
    assert!(!String::from_utf8_lossy(&output.stderr).contains("新しい質問・報告の設定が不正"));
    assert!(!f.root.path().join("conversation-bridge").exists());
    f.unchanged_legacy();
}

#[test]
fn conversation_bridge_owner_rule_default_still_requires_question_specific_proof() {
    let f = Fixture::new();
    let image = f.root.path().join("generated.png");
    fs::write(&image, b"\x89PNG\r\n\x1a\nsynthetic-image").unwrap();
    let mut decision: Value = serde_json::from_slice(&fs::read(&f.decision).unwrap()).unwrap();
    decision["owner"] = json!("100");
    decision["guild"] = json!("101");
    decision["parent"] = json!("102");
    fs::write(&f.decision, decision.to_string()).unwrap();
    let mut args = f.ask();
    args.attach.push(image);
    let default_proof = json!({"client_resource":true,"classification_unverified":false,"access_allowed":false,"protection_status":"protected","protection_categories":["client_project"],"classification_policy":"owner-client-rule-20261027","classification_basis":"owner_rule_unattributed_location"});
    let mut fake = Fake {
        guard_image_proof: Some(default_proof.clone()),
        qualify_images: true,
        ..Default::default()
    };
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    assert_eq!(fake.qualification_calls, 1);
    assert_eq!(fake.attachments.len(), 1);
    fake.mismatched_qualification = true;
    let sent = fake.calls.len();
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args).is_err());
    assert_eq!(fake.calls.len(), sent);
    for basis in [
        "legacy_exclusion",
        "client_registration",
        "client_department",
        "client_repository_id",
        "owner_rule_other_development_top",
        "mixed_client_record_store",
        "owner_rule_unattributed_record",
    ] {
        let mut proof = default_proof.clone();
        proof["classification_basis"] = json!(basis);
        let mut denied = Fake {
            guard_image_proof: Some(proof),
            qualify_images: true,
            ..Default::default()
        };
        assert!(bridge::try_ask(f.root.path(), &mut denied, &args).is_err());
        assert_eq!(denied.qualification_calls, 0);
        assert!(denied.attachments.is_empty());
    }
    let mut log = Fake {
        guard_image_proof: Some(default_proof),
        qualify_images: true,
        ..Default::default()
    };
    assert!(bridge::try_log(
        f.root.path(),
        &mut log,
        "進捗",
        "本文",
        None,
        false,
        &args.attach
    )
    .is_err());
    assert_eq!(log.qualification_calls, 0);
}

#[test]
fn qualified_normal_bridge_preserves_existing_exact_generated_image_admission() {
    let f = Fixture::new();
    let image = f.root.path().join("generated.png");
    fs::write(&image, b"\x89PNG\r\n\x1a\nsynthetic-image").unwrap();
    let mut decision: Value = serde_json::from_slice(&fs::read(&f.decision).unwrap()).unwrap();
    decision["owner"] = json!("100");
    decision["guild"] = json!("101");
    decision["parent"] = json!("102");
    fs::write(&f.decision, decision.to_string()).unwrap();
    let mut args = f.ask();
    args.cwd = Some("D:/repos/KaraokeMaker".into());
    args.attach.push(image);
    let allow = json!({"ok":true,"access_allowed":true,"client_resource":false,"classification_unverified":false});
    let unattributed = json!({"client_resource":true,"classification_unverified":false,"access_allowed":false,"protection_status":"protected","protection_categories":["client_project"],"classification_policy":"owner-client-rule-20261027","classification_basis":"owner_rule_unattributed_location"});
    let mut fake = Fake {
        source_proof: Some(allow.clone()),
        guard_image_proof: Some(unattributed.clone()),
        qualify_images: true,
        ..Default::default()
    };
    let registry = f.root.path().join("missing-list.txt");
    bridge::try_qualified_ask(f.root.path(), &mut fake, &registry, &args).unwrap();
    assert_eq!(fake.qualification_calls, 1);
    assert_eq!(fake.attachments.len(), 1);
    let mut denied = Fake {
        source_proof: Some(allow),
        guard_image_proof: Some(unattributed),
        qualify_images: true,
        mismatched_qualification: true,
        ..Default::default()
    };
    assert!(bridge::try_qualified_ask(f.root.path(), &mut denied, &registry, &args).is_err());
    assert!(denied.calls.is_empty());
    assert_eq!(denied.http_calls, 0);
}

#[test]
fn qualified_dryrun_does_not_promote_or_require_attachment_qualification() {
    let f = Fixture::new();
    let mut args = f.ask();
    args.cwd = Some("D:/repos/KaraokeMaker".into());
    args.dry_run = true;
    args.attach
        .push(f.root.path().join("unread-unqualified-image.png"));
    let mut fake = Fake {
        source_proof: Some(
            json!({"ok":true,"access_allowed":true,"client_resource":false,"classification_unverified":false}),
        ),
        ..Default::default()
    };
    assert!(bridge::try_qualified_ask(
        f.root.path(),
        &mut fake,
        &f.root.path().join("missing-list.txt"),
        &args
    )
    .unwrap()
    .is_none());
    assert_eq!(fake.qualification_calls, 0);
    assert!(fake.calls.is_empty());
    assert!(!f.root.path().join("conversation-bridge").exists());
}

#[cfg(windows)]
#[test]
fn ordinary_cli_fallthrough_keeps_source_lease_until_after_advice_consumption() {
    let f = Fixture::new();
    f.mode(r#"{"domain":"discord-conversation-mode-v1","enabled":false}"#);
    let mut args = f.ask();
    args.cwd = Some("D:/repos/KaraokeMaker".into());
    let mut fake = Fake {
        source_proof: Some(
            json!({"ok":true,"access_allowed":true,"client_resource":false,"classification_unverified":false}),
        ),
        ..Default::default()
    };
    let held = bridge::qualify_ask_sources(
        f.root.path(),
        &mut fake,
        &f.root.path().join("missing-list.txt"),
        &args,
    )
    .unwrap();
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args)
        .unwrap()
        .is_none());
    assert!(fs::write(&f.body, "changed before advice").is_err());
    assert_eq!(
        fs::read_to_string(&f.body).unwrap(),
        "画面案を選んでください"
    );
    drop(held);
    fs::write(&f.body, "released").unwrap();
    assert!(fake.calls.is_empty());
    assert_eq!(fake.http_calls, 0);
}

#[cfg(windows)]
#[test]
fn bridge_image_guard_and_snapshot_share_a_pinned_original_generation() {
    let f = Fixture::new();
    let image = f.root.path().join("generated.png");
    let original = b"\x89PNG\r\n\x1a\noriginal-image";
    fs::write(&image, original).unwrap();
    let mut args = f.ask();
    args.attach.push(image.clone());
    let mut fake = Fake {
        try_write_image_on_guard: Some(image.clone()),
        ..Default::default()
    };
    bridge::try_ask(f.root.path(), &mut fake, &args).unwrap();
    assert!(fake.image_write_was_blocked);
    assert_eq!(fake.attachments[0], original);
    assert_eq!(fs::read(image).unwrap(), original);
    assert_eq!(fake.http_calls, 0);
}

#[cfg(unix)]
#[test]
fn bridge_fifo_without_writer_is_rejected_before_guard_snapshot_or_child() {
    const CHILD: &str = "CC_ASK_OWNED_FIFO_TEST";
    if std::env::var_os(CHILD).is_none() {
        let test_name = if module_path!().ends_with("unix_bridge_acceptance") {
            "unix_bridge_acceptance::bridge_fifo_without_writer_is_rejected_before_guard_snapshot_or_child"
        } else {
            "bridge_fifo_without_writer_is_rejected_before_guard_snapshot_or_child"
        };
        let mut child = Command::new(std::env::current_exe().unwrap())
            .args(["--exact", test_name, "--nocapture"])
            .env(CHILD, "1")
            .spawn()
            .unwrap();
        let started = std::time::Instant::now();
        loop {
            if let Some(status) = child.try_wait().unwrap() {
                assert!(status.success());
                break;
            }
            if started.elapsed() > std::time::Duration::from_secs(2) {
                child.kill().unwrap();
                child.wait().unwrap();
                panic!("FIFO blocked the actual bridge before its child deadline");
            }
            std::thread::sleep(std::time::Duration::from_millis(10));
        }
        return;
    }
    use std::os::unix::ffi::OsStrExt;
    let f = Fixture::new();
    let path = f.root.path().join("input.png");
    let name = std::ffi::CString::new(path.as_os_str().as_bytes()).unwrap();
    assert_eq!(unsafe { libc::mkfifo(name.as_ptr(), 0o600) }, 0);
    let mut args = f.ask();
    args.attach.push(path);
    let mut fake = Fake::default();
    assert!(bridge::try_ask(f.root.path(), &mut fake, &args).is_err());
    assert!(fake.guard_calls.is_empty());
    assert!(fake.calls.is_empty());
    assert_eq!(fake.qualification_calls, 0);
    assert_eq!(fake.http_calls, 0);
    assert_eq!(
        fs::read_dir(f.root.path().join("conversation-bridge"))
            .unwrap()
            .count(),
        0
    );
    f.unchanged_legacy();
}

#[cfg(unix)]
#[test]
fn held_regular_body_replaced_with_fifo_is_rejected_without_blocking() {
    const CHILD: &str = "CC_ASK_REOPEN_FIFO_CHILD";
    if std::env::var_os(CHILD).is_none() {
        let name = if module_path!().ends_with("unix_bridge_acceptance") {
            "unix_bridge_acceptance::held_regular_body_replaced_with_fifo_is_rejected_without_blocking"
        } else {
            "held_regular_body_replaced_with_fifo_is_rejected_without_blocking"
        };
        let mut child = Command::new(std::env::current_exe().unwrap())
            .args(["--exact", name, "--nocapture"])
            .env(CHILD, "1")
            .spawn()
            .unwrap();
        let before = std::time::Instant::now();
        loop {
            if let Some(status) = child.try_wait().unwrap() {
                assert!(status.success());
                break;
            }
            if before.elapsed() > std::time::Duration::from_secs(2) {
                child.kill().unwrap();
                child.wait().unwrap();
                panic!("source reopen blocked on replaced FIFO")
            };
            std::thread::sleep(std::time::Duration::from_millis(10));
        }
        return;
    }
    let f = Fixture::new();
    let mut args = f.ask();
    args.cwd = Some("D:/repos/KaraokeMaker".into());
    let mut fake = Fake {
        source_proof: Some(
            json!({"ok":true,"access_allowed":true,"client_resource":false,"classification_unverified":false}),
        ),
        replace_with_fifo_on_guard: Some(f.body.clone()),
        ..Default::default()
    };
    assert!(bridge::try_qualified_ask(
        f.root.path(),
        &mut fake,
        &f.root.path().join("missing-list.txt"),
        &args
    )
    .is_err());
    assert_eq!(fake.replace_guard_count, 3);
    assert!(fake.calls.is_empty());
    assert_eq!(fake.http_calls, 0);
    f.unchanged_legacy();
}
