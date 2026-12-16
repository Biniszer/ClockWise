import { ChangeDetectionStrategy, Component, computed, model, signal } from '@angular/core';
import { NgTemplateOutlet } from '@angular/common';
import { ButtonModule } from 'primeng/button';

import { MEASURES } from '../../../api/measures';
import { measureText } from '../../shared/format';

export type Operator = '+' | '-' | '*' | '/';

export type Block =
  | { kind: 'measure'; code: string }
  | { kind: 'number'; value: number }
  | { kind: 'operator'; op: Operator }
  | { kind: 'group'; items: Block[] };

export const operatorText: Record<Operator, string> = { '+': '+', '-': '−', '*': '×', '/': '÷' };

export function serialize(blocks: readonly Block[]): string {
  return blocks
    .map((b) => {
      switch (b.kind) {
        case 'measure':
          return b.code;
        case 'number':
          return String(b.value);
        case 'operator':
          return b.op;
        case 'group':
          return `(${serialize(b.items)})`;
      }
    })
    .join(' ');
}

export function parse(text: string): Block[] {
  const tokens = text.match(/\d+(?:\.\d+)?|[A-Za-z_][\w.]*|[-+*/()]/g) ?? [];
  let i = 0;
  const level = (): Block[] => {
    const out: Block[] = [];
    while (i < tokens.length) {
      const t = tokens[i++];
      if (t === ')') {
        return out;
      }
      if (t === '(') {
        out.push({ kind: 'group', items: level() });
      } else if ('+-*/'.includes(t)) {
        out.push({ kind: 'operator', op: t as Operator });
      } else if (/^\d/.test(t)) {
        out.push({ kind: 'number', value: Number(t) });
      } else {
        out.push({ kind: 'measure', code: t });
      }
    }
    return out;
  };
  return level();
}

function at(blocks: Block[], path: readonly number[]): Block[] {
  let items = blocks;
  for (const i of path) {
    const b = items[i];
    if (b?.kind !== 'group') {
      return items;
    }
    items = b.items;
  }
  return items;
}

export function insert(blocks: readonly Block[], path: readonly number[], block: Block): Block[] {
  const copy = structuredClone(blocks) as Block[];
  at(copy, path).push(block);
  return copy;
}

export function removeLast(blocks: readonly Block[], path: readonly number[]): Block[] {
  const copy = structuredClone(blocks) as Block[];
  at(copy, path).pop();
  return copy;
}

@Component({
  selector: 'cw-expression',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, NgTemplateOutlet],
  styles: `
    .blocks,
    .tools {
      display: flex;
      flex-wrap: wrap;
      gap: 0.25rem;
      align-items: center;
      margin: 0.25rem 0;
    }
    .chip {
      border: 1px solid var(--cw-track);
      border-radius: 0.25rem;
      padding: 0.1rem 0.4rem;
    }
    .group {
      border-style: dashed;
    }
    .active {
      outline: 2px solid var(--p-primary-color, #4f46e5);
    }
    code {
      color: var(--p-text-muted-color, #6b7280);
    }
  `,
  template: `
    <ng-template #render let-items let-path="path">
      @for (b of items; track $index) {
        @switch (b.kind) {
          @case ('measure') {
            <span class="chip">{{ measureText(b.code) }}</span>
          }
          @case ('number') {
            <span class="chip">{{ b.value }}</span>
          }
          @case ('operator') {
            <span>{{ opText(b.op) }}</span>
          }
          @case ('group') {
            <span
              role="button"
              tabindex="0"
              class="chip group"
              [class.active]="same(path.concat($index))"
              (click)="$event.stopPropagation(); target.set(path.concat($index))"
              (keydown.enter)="$event.stopPropagation(); target.set(path.concat($index))"
            >
              (
              <ng-container *ngTemplateOutlet="render; context: { $implicit: b.items, path: path.concat($index) }" />
              )
            </span>
          }
        }
      }
    </ng-template>
    <div class="blocks" data-test="blocks" [class.active]="target().length === 0">
      <ng-container *ngTemplateOutlet="render; context: { $implicit: blocks(), path: [] }" />
    </div>
    <div class="tools">
      <select #measure data-test="add-measure-select">
        @for (m of measures; track m) {
          <option [value]="m">{{ measureText(m) }}</option>
        }
      </select>
      <p-button
        label="Measure"
        [text]="true"
        (onClick)="add({ kind: 'measure', code: measure.value })"
        data-test="add-measure"
        i18n-label="@@expression.measure"
      />
      <input #num type="number" step="any" class="number" data-test="number" />
      <p-button
        label="Number"
        [text]="true"
        (onClick)="addNumber(num.value)"
        data-test="add-number"
        i18n-label="@@expression.number"
      />
      @for (op of ops; track op) {
        <p-button
          [label]="operatorText[op]"
          [text]="true"
          (onClick)="add({ kind: 'operator', op })"
          [attr.data-test]="'op-' + op"
        />
      }
      <p-button label="( )" [text]="true" (onClick)="openGroup()" data-test="group" />
      <p-button
        label="Main level"
        [text]="true"
        [disabled]="target().length === 0"
        (onClick)="target.set([])"
        i18n-label="@@expression.mainLevel"
      />
      <p-button
        label="Close group"
        [text]="true"
        [disabled]="target().length === 0"
        (onClick)="closeGroup()"
        i18n-label="@@expression.closeGroup"
      />
      <p-button icon="pi pi-delete-left" [text]="true" (onClick)="undo()" data-test="undo" />
    </div>
    <code data-test="expression-text">{{ text() }}</code>
  `,
})
export class ExpressionBuilder {
  readonly measures = MEASURES;
  readonly ops: readonly Operator[] = ['+', '-', '*', '/'];
  readonly operatorText = operatorText;
  readonly measureText = measureText;
  readonly blocks = model<Block[]>([]);
  readonly target = signal<number[]>([]);
  readonly text = computed(() => serialize(this.blocks()));

  opText(op: string): string {
    return operatorText[op as Operator] ?? op;
  }

  same(path: readonly number[]): boolean {
    const t = this.target();
    return t.length === path.length && t.every((v, i) => v === path[i]);
  }

  add(block: Block): void {
    this.blocks.set(insert(this.blocks(), this.target(), block));
  }

  addNumber(value: string): void {
    if (value !== '' && Number.isFinite(Number(value))) {
      this.add({ kind: 'number', value: Number(value) });
    }
  }

  openGroup(): void {
    const path = this.target();
    const index = at(structuredClone(this.blocks()), path).length;
    this.add({ kind: 'group', items: [] });
    this.target.set([...path, index]);
  }

  closeGroup(): void {
    this.target.set(this.target().slice(0, -1));
  }

  undo(): void {
    this.blocks.set(removeLast(this.blocks(), this.target()));
  }
}
