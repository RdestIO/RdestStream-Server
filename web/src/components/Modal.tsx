import type { ReactNode } from 'react';

/** Centered modal card over a click-to-close backdrop. */
export default function Modal({
  onClose,
  wide,
  children,
}: {
  onClose(): void;
  wide?: boolean;
  children: ReactNode;
}) {
  return (
    <div className="modal-backdrop" onClick={onClose}>
      <div
        className={`modal card${wide ? ' wide' : ''}`}
        role="dialog"
        aria-modal="true"
        onClick={(e) => e.stopPropagation()}
      >
        {children}
      </div>
    </div>
  );
}
