// SPDX-License-Identifier: Apache-2.0
import { createSignal, For, Show } from 'solid-js';
import { timestampDate } from '@bufbuild/protobuf/wkt';
import type { AttachmentDownloadLink, AttachmentRef } from '@workfort/proto';
import { COPY } from './copy';
import { inLine, size } from './format';
import { Icon } from './icons';
import { Button, createAction, Failure, Notice } from './ui';

/** Gives a link of the storage to the browser, which has no sign-in of the Fort there. */
function openOutside(link: AttachmentDownloadLink): void {
  window.open(link.url, '_blank', 'noopener,noreferrer');
}

function FileRow(props: { file: AttachmentRef; link: (id: string) => Promise<AttachmentDownloadLink>; remove?: (id: string) => void; busy?: boolean }) {
  const action = createAction();
  const [expired, setExpired] = createSignal(false, { ownedWrite: true });
  let link: AttachmentDownloadLink | undefined;

  const fresh = () =>
    action.run(async () => {
      link = await props.link(props.file.id);
      setExpired(false);
      openOutside(link);
    });
  const download = () => {
    if (!link) return void fresh();
    // A link that was given out before may have run out since.
    if (!link.expiresAt || timestampDate(link.expiresAt).getTime() <= Date.now()) return setExpired(true);
    openOutside(link);
  };
  const name = () => inLine(props.file.filename);
  return (
    <>
      <div class={props.file.removed ? 'up-file up-gone' : 'up-file'}>
        <span class="up-tile">
          <Icon name="file" size={20} />
        </span>
        <div class="up-lines">
          <span class="up-filename" title={name()}>
            {name()}
          </span>
          <span data-void-type="caption">{props.file.removed ? COPY.removed : size(props.file.sizeBytes)}</span>
        </div>
        <void-actions>
          <Show when={!props.file.removed}>
            <Button size="sm" label={`${COPY.download} ${name()}`} disabled={action.busy()} onPress={download}>
              {COPY.download}
            </Button>
          </Show>
          <Show when={props.remove}>
            <Button size="sm" label={`${COPY.remove} ${name()}`} disabled={props.busy} onPress={() => props.remove?.(props.file.id)}>
              {COPY.remove}
            </Button>
          </Show>
        </void-actions>
      </div>
      <Show when={expired()}>
        <Notice
          color="warning"
          action={
            <Button size="sm" disabled={action.busy()} onPress={() => void fresh()}>
              {COPY.newLink}
            </Button>
          }
        >
          {COPY.linkExpired}
        </Notice>
      </Show>
      <Failure error={action.error()} />
    </>
  );
}

export function Files(props: {
  files: readonly AttachmentRef[];
  link: (id: string) => Promise<AttachmentDownloadLink>;
  remove?: (id: string) => void;
  busy?: boolean;
}) {
  return (
    <Show when={props.files.length > 0}>
      <section class="up-files" aria-label={COPY.attachments}>
        <For each={props.files} keyed={(f: AttachmentRef) => f.id}>
          {(f) => <FileRow file={f()} link={props.link} remove={props.remove} busy={props.busy} />}
        </For>
      </section>
    </Show>
  );
}
