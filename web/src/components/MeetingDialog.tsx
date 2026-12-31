// Schedule a meeting in Pocket Calendar (with attendees + video meeting link + iMIP invites).
import { useState } from 'react'
import { api, V1 } from '../lib/api'
import { localInput } from '../lib/mail'
import type { Address } from '../lib/types'
import { AddressField } from './AddressField'
import { Icon } from './icons'
import { Field, Modal, Switch, useToast } from './ui'

export interface MeetingCreated {
  event_id: string
  title: string
  conference?: string
  url?: string
  message?: string
}

export function MeetingDialog({
  initialTitle = '',
  initialAttendees = [],
  messageId,
  videoAvailable,
  onClose,
  onDone,
}: {
  initialTitle?: string
  initialAttendees?: Address[]
  messageId?: number
  videoAvailable: boolean
  onClose: () => void
  onDone: (res: MeetingCreated) => void
}) {
  const { toast } = useToast()
  const start0 = new Date()
  start0.setMinutes(0, 0, 0)
  start0.setHours(start0.getHours() + 1)
  const [title, setTitle] = useState(initialTitle.replace(/^(re|fwd|fw):\s*/i, '').trim())
  const [attendees, setAttendees] = useState<Address[]>(initialAttendees)
  const [start, setStart] = useState(localInput(start0))
  const [end, setEnd] = useState(localInput(new Date(start0.getTime() + 3600000)))
  const [allDay, setAllDay] = useState(false)
  const [location, setLocation] = useState('')
  const [video, setVideo] = useState(videoAvailable)
  const [busy, setBusy] = useState(false)

  const save = async () => {
    setBusy(true)
    try {
      const body = {
        title: title.trim() || 'Meeting',
        start: allDay ? start.slice(0, 10) : new Date(start).toISOString(),
        end: allDay ? end.slice(0, 10) : new Date(end).toISOString(),
        all_day: allDay,
        location: location.trim(),
        attendees,
        video,
        message_id: messageId || 0,
      }
      const r = await api.post<MeetingCreated>(`${V1}/meetings`, body)
      onDone(r)
    } catch (e) {
      toast((e as Error).message, 'err')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal
      title="New meeting"
      onClose={onClose}
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>Cancel</button>
          <button type="button" className="btn primary" disabled={busy || !title.trim()} onClick={save}>
            <Icon name="calendar-plus" size={14} />
            {busy ? 'Scheduling…' : attendees.length ? 'Create & send invite' : 'Create meeting'}
          </button>
        </>
      }
    >
      <div className="stack">
        <Field label="Title">
          <input value={title} onChange={e => setTitle(e.target.value)} placeholder="Meeting title" autoFocus />
        </Field>
        <div className="field">
          <label className="field-label">Invitees</label>
          <div style={{ border: '1px solid var(--border)', borderRadius: 8, padding: '2px 6px' }}>
            <AddressField label="To" value={attendees} onChange={setAttendees} />
          </div>
          <div className="help small muted">External guests receive a standard .ics calendar invitation from your mail account.</div>
        </div>
        <label className="check-row">
          <Switch size="sm" checked={allDay} onChange={setAllDay} label="All day" />
          All day
        </label>
        <div className="two-col tight">
          <Field label="Starts">
            <input type={allDay ? 'date' : 'datetime-local'} value={allDay ? start.slice(0, 10) : start} onChange={e => setStart(e.target.value)} />
          </Field>
          <Field label="Ends">
            <input type={allDay ? 'date' : 'datetime-local'} value={allDay ? end.slice(0, 10) : end} onChange={e => setEnd(e.target.value)} />
          </Field>
        </div>
        {videoAvailable && (
          <label className="check-row">
            <Switch size="sm" checked={video} onChange={setVideo} label="Video meeting" />
            Add video meeting link
          </label>
        )}
        <Field label="Where (optional)">
          <input value={location} onChange={e => setLocation(e.target.value)} placeholder={video ? 'Leave empty to use the video meeting link' : 'Room or place'} />
        </Field>
      </div>
    </Modal>
  )
}
