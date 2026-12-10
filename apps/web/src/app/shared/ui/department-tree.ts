import { ChangeDetectionStrategy, Component, input, model } from '@angular/core';

import { TreeNode } from '../tree';

@Component({
  selector: 'cw-department-tree',
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `
    <ul class="tree" role="tree">
      @for (node of nodes(); track node.id) {
        <li role="treeitem" [style.padding-left.rem]="node.depth" [attr.aria-selected]="node.id === selected()">
          <button type="button" [class.active]="node.id === selected()" (click)="selected.set(node.id)">
            {{ node.name }}
          </button>
        </li>
      }
    </ul>
  `,
  styles: `
    .tree {
      list-style: none;
      margin: 0;
      padding: 0;
    }
    button {
      background: none;
      border: none;
      padding: 0.15rem 0.25rem;
      cursor: pointer;
      text-align: left;
    }
    button.active {
      font-weight: 600;
      text-decoration: underline;
    }
  `,
})
export class DepartmentTree {
  readonly nodes = input.required<readonly TreeNode[]>();
  readonly selected = model<string | null>(null);
}
