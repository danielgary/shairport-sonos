package sonos

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type argument struct{ name, value string }

func arg(name, value string) argument { return argument{name, value} }

// SOAPError carries an explicit device failure without logging response bodies.
type SOAPError struct {
	Action            string
	HTTPStatus        int
	Code, Description string
}

func (e *SOAPError) Error() string {
	if code, err := strconv.Atoi(e.Code); err == nil {
		return fmt.Sprintf("Sonos %s: HTTP %d, UPnP %d", e.Action, e.HTTPStatus, code)
	}
	return fmt.Sprintf("Sonos %s: HTTP %d, UPnP fault", e.Action, e.HTTPStatus)
}

func (c *Controller) call(ctx context.Context, d Device, service, action string, args ...argument) (result map[string]string, resultErr error) {
	started := time.Now()
	phase := "request_build"
	status := 0
	defer func() { reportAction(ctx, c.attempted.Load(), service, action, phase, started, status, &resultErr) }()
	s, ok := d.Services[service]
	if !ok {
		return nil, fmt.Errorf("%s service missing in description", service)
	}
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body><u:` + action + ` xmlns:u="` + s.Type + `">`)
	for _, a := range args {
		b.WriteString("<" + a.name + ">")
		_ = xml.EscapeText(&b, []byte(a.value))
		b.WriteString("</" + a.name + ">")
	}
	b.WriteString("</u:" + action + "></s:Body></s:Envelope>")
	req, e := http.NewRequestWithContext(ctx, "POST", s.ControlURL, &b)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header.Set("SOAPACTION", `"`+s.Type+`#`+action+`"`)
	phase = "response_headers"
	res, e := c.client.Do(req)
	if e != nil {
		return nil, e
	}
	defer res.Body.Close()
	status = res.StatusCode
	phase = "response_body"
	body, e := readBounded(res.Body)
	if e != nil {
		return nil, e
	}
	fields := map[string]string{}
	phase = "response_xml"
	dec := xml.NewDecoder(bytes.NewReader(body))
	var stack []string
	fault := false
	response := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s invalid SOAP XML: %w", action, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
			if t.Name.Local == "Fault" {
				fault = true
			}
			if t.Name.Local == action+"Response" {
				response = true
			}
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) > 0 {
				fields[stack[len(stack)-1]] += string(t)
			}
		}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 || fault {
		phase = "soap_fault"
		return nil, &SOAPError{Action: action, HTTPStatus: res.StatusCode, Code: fields["errorCode"], Description: strings.TrimSpace(fields["errorDescription"])}
	}
	if !response {
		return nil, errors.New("SOAP response is missing the expected action result")
	}
	phase = "complete"
	return fields, nil
}

func instance() argument { return arg("InstanceID", "0") }
